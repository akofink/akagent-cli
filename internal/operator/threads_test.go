package operator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// deliver puts a message in the operator inbox, as an agent would.
func (f *fixture) deliver(t *testing.T, from, id, text, replyTo string) {
	t.Helper()
	f.now = f.now.Add(time.Second)
	if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: id, To: f.svc.Address, From: from, Text: text, ReplyTo: replyTo, CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) acked(t *testing.T, id string) bool {
	t.Helper()
	m, err := f.svc.Store.ReadMessage(f.svc.Address, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.AckedAt != nil
}

func mustMsg(t *testing.T, env MsgEnvelope) string {
	t.Helper()
	text, err := EncodeMsg(env)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestDecodeMsgPlainAndEnvelope(t *testing.T) {
	env, ok := DecodeMsg("just words")
	if ok || env.Text != "just words" || env.Thread != "" {
		t.Fatalf("plain = %+v %v", env, ok)
	}
	text := mustMsg(t, MsgEnvelope{Thread: "t-1", Task: "task-9", Name: "Reviewer", Text: "hello\nworld"})
	env, ok = DecodeMsg(text)
	if !ok || env.Thread != "t-1" || env.Task != "task-9" || env.Name != "Reviewer" || env.Text != "hello\nworld" {
		t.Fatalf("envelope = %+v %v", env, ok)
	}
	// A broken or empty envelope is plain text, never an error.
	for _, bad := range []string{MsgTag + "{nope", MsgTag + `{"text":"  "}`, MsgTag} {
		env, ok := DecodeMsg(bad)
		if ok || env.Text != bad {
			t.Fatalf("%q = %+v %v", bad, env, ok)
		}
	}
	// Invalid ids are dropped, names are neutralized and bounded.
	env, _ = DecodeMsg(MsgTag + `{"thread":"bad id!","task":"x y","name":"a\u001b[2Jb\n` + strings.Repeat("n", 100) + `","text":"t"}`)
	if env.Thread != "" || env.Task != "" || strings.ContainsAny(env.Name, "\x1b\n") || len(env.Name) > MaxNameRunes+3 {
		t.Fatalf("sanitize = %+v", env)
	}
}

func TestThreadGroupingEnvelopeReplyToAndSender(t *testing.T) {
	f := newFixture(t)
	// 1. Envelope thread id groups two different senders into one thread.
	f.deliver(t, "agent:a", "m1", mustMsg(t, MsgEnvelope{Thread: "review-7", Text: "first"}), "")
	f.deliver(t, "agent:b", "m2", mustMsg(t, MsgEnvelope{Thread: "review-7", Text: "second"}), "")
	// 2. Plain message: sender fallback.
	f.deliver(t, "agent:c", "m3", "plain one", "")
	// 3. A reply_to chain joins the thread of an indexed message.
	f.deliver(t, "agent:c", "m4", "plain two", "m3")
	f.deliver(t, "agent:other", "m5", "chained from another sender", "m1")
	res, err := f.svc.Threads()
	if err != nil || len(res.Warnings) > 0 {
		t.Fatalf("threads = %+v, %v", res, err)
	}
	by := map[string]ThreadSummary{}
	for _, th := range res.Threads {
		by[th.ID] = th
	}
	if len(res.Threads) != 2 || by["review-7"].Count != 3 || by["agent:c"].Count != 2 {
		t.Fatalf("grouping = %+v", res.Threads)
	}
	if by["review-7"].Unread != 3 || res.Unread != 5 || res.UnreadThreads != 2 {
		t.Fatalf("unread = %+v", res)
	}
	for _, id := range []string{"m1", "m2", "m3", "m4", "m5"} {
		if !f.acked(t, id) {
			t.Fatalf("%s should be acknowledged after indexing", id)
		}
	}
	// Asks are never touched by ingest.
	ask := f.ask(t, "agent:z", confirm("still an ask?"))
	if _, err := f.svc.Threads(); err != nil || f.acked(t, ask.ID) {
		t.Fatal("ingest must leave asks alone")
	}
}

func TestPlainReplyIsNeverMalformed(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "workflow:v1:"+strings.Repeat("ab", 32), "r1", "ok, going ahead", "")
	res, err := f.svc.List()
	if err != nil || res.Malformed != 0 || res.Open != 0 || res.Indexed != 1 {
		t.Fatalf("list = %+v, %v", res, err)
	}
}

func TestIngestIndexesBeforeAck(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "hello", "")
	// Make the index unwritable: a directory sits where the file goes.
	ixPath := filepath.Join(f.svc.Store.Root(), IndexFile)
	if err := os.Mkdir(ixPath, 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.Ingest()
	if err != nil || len(res.Warnings) == 0 || res.Indexed != 0 {
		t.Fatalf("ingest = %+v, %v", res, err)
	}
	if f.acked(t, "m1") {
		t.Fatal("a message the index could not take must stay unacknowledged")
	}
	// The ask list does not show it as malformed either.
	if l, err := f.svc.List(); err != nil || l.Open != 0 || l.Malformed != 0 {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if _, err := f.svc.Threads(); err == nil {
		t.Fatal("an unreadable index is an error for the thread list")
	}
	_ = os.Remove(ixPath)
	if res, err := f.svc.Ingest(); err != nil || res.Indexed != 1 || !f.acked(t, "m1") {
		t.Fatalf("recovery = %+v, %v", res, err)
	}
}

func TestIngestIsIdempotentAfterCrashBeforeAck(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "hello", "")
	ix := f.svc.index()
	if _, err := ix.Append(Record{Kind: "msg", ID: "m1", Thread: "agent:a", Peer: "agent:a", Dir: "in", At: f.now, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.Ingest()
	if err != nil || res.Indexed != 0 || !f.acked(t, "m1") {
		t.Fatalf("ingest = %+v, %v", res, err)
	}
	tl, _ := f.svc.Threads()
	if len(tl.Threads) != 1 || tl.Threads[0].Count != 1 {
		t.Fatalf("duplicate indexed: %+v", tl.Threads)
	}
}

func TestSendRecordsAndEnvelopes(t *testing.T) {
	f := newFixture(t)
	// Plain send keeps plain text and is recorded under the recipient thread.
	res, err := f.svc.Send(SendInput{To: "agent:a", Text: "ping"})
	if err != nil || res.Thread != "agent:a" || res.Warning != "" {
		t.Fatalf("plain send = %+v, %v", res, err)
	}
	m, _ := f.svc.Store.ReadMessage("agent:a", res.ID)
	if m.Text != "ping" {
		t.Fatalf("plain text changed: %q", m.Text)
	}
	// A thread send wraps the text in the envelope with the thread id.
	res, err = f.svc.Send(SendInput{To: "agent:a", Text: "second", Thread: "t-9", Task: "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	m, _ = f.svc.Store.ReadMessage("agent:a", res.ID)
	env, ok := DecodeMsg(m.Text)
	if !ok || env.Thread != "t-9" || env.Task != "task-1" || env.Text != "second" {
		t.Fatalf("envelope = %q", m.Text)
	}
	// The agent replies in the thread: both directions in one conversation.
	f.deliver(t, "agent:a", "a1", mustMsg(t, MsgEnvelope{Thread: "t-9", Text: "done"}), res.ID)
	v, err := f.svc.Thread("t-9", 0, false)
	if err != nil || len(v.Messages) != 2 || v.Messages[0].Dir != "out" || v.Messages[1].Dir != "in" || v.Messages[1].Text != "done" {
		t.Fatalf("thread = %+v, %v", v, err)
	}
	// A reply_to a sent message joins its thread even without an envelope id.
	f.deliver(t, "agent:a", "a2", "plain follow up", res.ID)
	v, _ = f.svc.Thread("t-9", 0, false)
	if len(v.Messages) != 3 {
		t.Fatalf("reply_to chain: %+v", v.Messages)
	}
	// Oversize after wrapping is refused before anything is sent.
	if _, err := f.svc.Send(SendInput{To: "agent:a", Text: strings.Repeat("x", MaxSendTextBytes-10), Thread: "t-9"}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("oversize = %v", err)
	}
	if _, err := f.svc.Send(SendInput{To: "agent:a", Text: "x", Thread: "bad thread"}); err == nil {
		t.Fatal("bad thread id must be refused")
	}
}

func TestUnreadClearsOnOpenAndReturnsOnNewMessage(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "one", "")
	f.deliver(t, "agent:a", "m2", "two", "")
	tl, _ := f.svc.Threads()
	if tl.Unread != 2 {
		t.Fatalf("unread = %d", tl.Unread)
	}
	v, err := f.svc.Thread("agent:a", 0, true)
	if err != nil || v.Summary.Unread != 2 {
		t.Fatalf("open = %+v, %v", v.Summary, err)
	}
	if tl, _ = f.svc.Threads(); tl.Unread != 0 || tl.UnreadThreads != 0 {
		t.Fatalf("not cleared: %+v", tl)
	}
	f.deliver(t, "agent:a", "m3", "three", "")
	if tl, _ = f.svc.Threads(); tl.Unread != 1 {
		t.Fatalf("new message unread = %d", tl.Unread)
	}
	// Reading without markRead leaves the marker; an operator send is not unread.
	if _, err := f.svc.Thread("agent:a", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Send(SendInput{To: "agent:a", Text: "ack"}); err != nil {
		t.Fatal(err)
	}
	if tl, _ = f.svc.Threads(); tl.Unread != 1 {
		t.Fatalf("unread after send = %d", tl.Unread)
	}
}

func TestIndexBoundsByCountAgeAndBytes(t *testing.T) {
	f := newFixture(t)
	ix := f.svc.index()
	rec := func(i int, at time.Time, text string) Record {
		return Record{Kind: "msg", ID: fmt.Sprintf("m%05d", i), Thread: "agent:a", Peer: "agent:a", Dir: "in", At: at, Text: text}
	}
	// Count: more than the cap trims to the cap, newest kept.
	var batch []Record
	for i := 0; i < MaxIndexRecords; i++ {
		batch = append(batch, rec(i, f.now, "x"))
	}
	if _, err := ix.Append(batch...); err != nil {
		t.Fatal(err)
	}
	for i := MaxIndexRecords; i < MaxIndexRecords+30; i++ {
		if _, err := ix.Append(rec(i, f.now, "x")); err != nil {
			t.Fatal(err)
		}
	}
	st, err := ix.Load()
	if err != nil || len(st.Messages) > MaxIndexRecords || len(st.Messages) < MaxIndexRecords-1 {
		t.Fatalf("count bound: %d, %v", len(st.Messages), err)
	}
	if st.Messages[len(st.Messages)-1].ID != fmt.Sprintf("m%05d", MaxIndexRecords+29) || st.Has("m00000") {
		t.Fatal("trim must drop the oldest records")
	}
	// Age: records older than the window go on the next write.
	old := f.now.Add(-MaxIndexAge - time.Hour)
	f.svc.Store.Root()
	if err := os.WriteFile(ix.Path(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Append(rec(1, old, "old"), rec(2, f.now, "new")); err != nil {
		t.Fatal(err)
	}
	st, _ = ix.Load()
	if len(st.Messages) != 1 || st.Messages[0].Text != "new" {
		t.Fatalf("age bound: %+v", st.Messages)
	}
	// Bytes: large messages trim to the byte budget.
	big := strings.Repeat("y", 15*1024)
	var bigs []Record
	for i := 0; i < 200; i++ {
		bigs = append(bigs, rec(1000+i, f.now, big))
	}
	if _, err := ix.Append(bigs...); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Append(rec(5000, f.now, big)); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(ix.Path())
	if info.Size() > MaxIndexBytes {
		t.Fatalf("byte bound: %d", info.Size())
	}
	// Mode is 0600.
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
}

func TestReadMarkersSurviveTrimming(t *testing.T) {
	f := newFixture(t)
	ix := f.svc.index()
	mk := func(i int, dir string) Record {
		return Record{Kind: "msg", ID: fmt.Sprintf("n%05d", i), Thread: "t", Peer: "agent:a", Dir: dir, At: f.now, Text: "x"}
	}
	for i := 0; i < 5; i++ {
		if _, err := ix.Append(mk(i, "in")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ix.Append(Record{Kind: "read", Thread: "t"}); err != nil {
		t.Fatal(err)
	}
	var outs []Record
	for i := 5; i < MaxIndexRecords+10; i++ {
		outs = append(outs, mk(i, "out"))
	}
	if _, err := ix.Append(outs...); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Append(mk(9999, "in")); err != nil {
		t.Fatal(err)
	}
	st, _ := ix.Load()
	if n := st.unread("t"); n != 1 {
		t.Fatalf("unread after trim = %d, want only the newest incoming message", n)
	}
}

func TestCorruptIndexLinesAreSkipped(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "hello", "")
	if _, err := f.svc.Threads(); err != nil {
		t.Fatal(err)
	}
	path := f.svc.index().Path()
	data, _ := os.ReadFile(path)
	junk := "not json\n{\"v\":1,\"k\":\"msg\"}\n{\"v\":9,\"k\":\"msg\",\"id\":\"x\"}\n\x00\x01\n"
	if err := os.WriteFile(path, append([]byte(junk), data...), 0o600); err != nil {
		t.Fatal(err)
	}
	tl, err := f.svc.Threads()
	if err != nil || len(tl.Threads) != 1 || tl.Corrupt != 4 || len(tl.Warnings) == 0 {
		t.Fatalf("threads = %+v, %v", tl, err)
	}
	// Appending still works and keeps the good lines.
	f.deliver(t, "agent:a", "m2", "again", "")
	if tl, err = f.svc.Threads(); err != nil || tl.Threads[0].Count != 2 {
		t.Fatalf("after append = %+v, %v", tl, err)
	}
}

func TestUnreadableIndexIsAnError(t *testing.T) {
	f := newFixture(t)
	path := f.svc.index().Path()
	if err := os.WriteFile(path, []byte("x\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	if _, err := f.svc.Threads(); err == nil || !strings.Contains(err.Error(), "thread index") {
		t.Fatalf("err = %v", err)
	}
}

func TestKillSwitchBlocksThreadAccess(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "hello", "")
	f.svc.Switch = func() SwitchState { return SwitchState{Reason: "test off"} }
	if _, err := f.svc.Threads(); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("threads = %v", err)
	}
	if _, err := f.svc.Thread("agent:a", 0, true); err == nil {
		t.Fatal("thread read while disabled")
	}
	if _, err := f.svc.Send(SendInput{To: "agent:a", Text: "x", Thread: "t"}); err == nil {
		t.Fatal("send while disabled")
	}
	if r, err := f.svc.Ingest(); err == nil || r.Indexed != 0 {
		t.Fatal("ingest while disabled")
	}
	if got := f.svc.Suggest(); got != nil {
		t.Fatal("suggest while disabled")
	}
	if _, err := os.Stat(f.svc.index().Path()); err == nil {
		t.Fatal("the index was touched while disabled")
	}
	if f.acked(t, "m1") {
		t.Fatal("a message was acknowledged while disabled")
	}
}

func TestReadOnlyServiceNeverIngestsOrMarks(t *testing.T) {
	f := newFixture(t)
	f.deliver(t, "agent:a", "m1", "hello", "")
	f.svc.ReadOnly = true
	tl, err := f.svc.Threads()
	if err != nil || len(tl.Threads) != 0 || tl.Pending != 1 || f.acked(t, "m1") {
		t.Fatalf("read-only = %+v, %v", tl, err)
	}
	l, err := f.svc.List()
	if err != nil || l.Open != 0 || l.Malformed != 0 {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if _, err := os.Stat(f.svc.index().Path()); err == nil {
		t.Fatal("read-only service wrote the index")
	}
}

func TestFindThreadByIDNameAndAmbiguity(t *testing.T) {
	list := []ThreadSummary{
		{ID: "t-1", Peer: "task:one", Name: Name{Display: "Fix login"}},
		{ID: "t-2", Peer: "task:two", Name: Name{Display: "Fix logout"}},
		{ID: "agent:z", Peer: "agent:z", Name: Name{Display: "agent:z"}},
	}
	if got, err := FindThread(list, "t-2"); err != nil || got.ID != "t-2" {
		t.Fatalf("id: %+v %v", got, err)
	}
	if got, err := FindThread(list, "fix LOGIN"); err != nil || got.ID != "t-1" {
		t.Fatalf("name: %+v %v", got, err)
	}
	if got, err := FindThread(list, "logout"); err != nil || got.ID != "t-2" {
		t.Fatalf("substring: %+v %v", got, err)
	}
	if _, err := FindThread(list, "fix"); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := FindThread(list, "nothing"); err == nil {
		t.Fatal("missing thread")
	}
}

func TestNameDerivationAndFallbacks(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.Store.WriteManifest("task-abc", store.Manifest{Title: "Fix the login flow", Lifecycle: "running", Condition: "active"}); err != nil {
		t.Fatal(err)
	}
	n := NewNamer(f.svc.Store)
	hash := "workflow:v1:" + strings.Repeat("0123456789abcdef", 4)
	cases := []struct {
		name                  string
		addr, hint, claim     string
		display, full, source string
	}{
		{"task record", "task:task-abc", "", "", "Fix the login flow", "Fix the login flow (task task-abc)", SourceTask},
		{"task without record", "task:ghost", "", "", "task ghost", "task ghost", SourceFallback},
		{"opaque hash", hash, "", "", "agent 01234567", "agent 01234567", SourceFallback},
		{"sender name wins", hash, "Reviewer Bot", "", "Reviewer Bot", "Reviewer Bot", SourceSender},
		{"claimed task", hash, "", "task-abc", "Fix the login flow", "Fix the login flow (task task-abc)", SourceClaimedTask},
		{"claimed task missing", hash, "", "task-none", "agent 01234567", "agent 01234567", SourceFallback},
		{"short address kept", "agent:one", "", "", "agent:one", "agent:one", SourceFallback},
	}
	for _, c := range cases {
		got := n.Resolve(c.addr, c.hint, c.claim)
		if got.Display != c.display || got.Full != c.full || got.Source != c.source || got.Raw != c.addr {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	// The same opaque address always gets the same short form.
	first, second := FallbackName(hash), FallbackName(hash)
	if first != second || first == FallbackName("workflow:v1:"+strings.Repeat("f", 64)) {
		t.Fatal("fallback must be stable and distinguish addresses")
	}
	// A hostile task title is neutralized.
	if err := f.svc.Store.WriteManifest("task-evil", store.Manifest{Title: "bad\x1b[2J\ntitle", Lifecycle: "running", Condition: "active"}); err != nil {
		t.Fatal(err)
	}
	if got := n.Resolve("task:task-evil", "", ""); strings.ContainsAny(got.Display, "\x1b\n") {
		t.Fatalf("title not neutralized: %q", got.Display)
	}
}

func TestThreadNameUsesSenderHintAndTaskClaim(t *testing.T) {
	f := newFixture(t)
	hash := "workflow:v1:" + strings.Repeat("cd", 32)
	f.deliver(t, hash, "m1", mustMsg(t, MsgEnvelope{Name: "Ruby", Text: "hi"}), "")
	tl, _ := f.svc.Threads()
	if tl.Threads[0].Name.Display != "Ruby" || tl.Threads[0].Name.Raw != hash {
		t.Fatalf("name = %+v", tl.Threads[0].Name)
	}
}

func TestSuggestRanksByTaskStatus(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	f.svc.Now = func() time.Time { return now }
	st := f.svc.Store
	write := func(id, title string, m store.Manifest) {
		t.Helper()
		m.Title = title
		if err := st.WriteManifest(id, m); err != nil {
			t.Fatal(err)
		}
	}
	write("t-finished", "Finished job", store.Manifest{Lifecycle: "finished", Condition: "none", HeartbeatAt: now.Add(-3 * time.Hour)})
	write("t-waiting", "Waiting job", store.Manifest{Lifecycle: "running", Condition: "waiting", HeartbeatAt: now.Add(-time.Hour)})
	write("t-active", "Active job", store.Manifest{Lifecycle: "running", Condition: "active", HeartbeatAt: now.Add(-10 * time.Second)})
	write("t-blocked", "Blocked job", store.Manifest{Lifecycle: "running", Condition: "blocked", HeartbeatAt: now.Add(-time.Minute)})
	write("t-ancient", "Ancient finished", store.Manifest{Lifecycle: "finished", Condition: "none", HeartbeatAt: now.Add(-400 * time.Hour)})
	write("t-stale", "Stale unknown", store.Manifest{Lifecycle: "running", Condition: "active", HeartbeatAt: now.Add(-time.Hour)})
	// A task whose manifest looks idle but has an active execution ranks active.
	write("t-exec", "Exec job", store.Manifest{Lifecycle: "created", Condition: "none"})
	if _, _, err := st.CreateExecution("t-exec", store.Execution{ID: "ex-1", TaskID: "t-exec", Label: "external", Target: "external", Lifecycle: "created", Condition: "active"}, nil); err != nil {
		t.Fatal(err)
	}
	// ObservedAt is the write time (now), so the ancient task only drops out by age
	// when the service clock moves forward; check order first.
	got := f.svc.Suggest()
	var order []string
	for _, s := range got {
		order = append(order, s.Task+":"+s.Status)
		if s.Addr != "task:"+s.Task {
			t.Fatalf("address convention broken: %+v", s)
		}
	}
	// Active tier: t-active and t-exec (most recent activity first). Then waiting
	// and blocked. Then finished. t-stale is unknown and excluded.
	if len(got) < 6 || got[0].Tier != TierActive || got[1].Tier != TierActive {
		t.Fatalf("order = %v", order)
	}
	tiers := []int{}
	for _, s := range got {
		tiers = append(tiers, s.Tier)
	}
	for i := 1; i < len(tiers); i++ {
		if tiers[i] < tiers[i-1] {
			t.Fatalf("tiers not ascending: %v (%v)", tiers, order)
		}
	}
	has := func(id, status string) bool {
		for _, s := range got {
			if s.Task == id && s.Status == status {
				return true
			}
		}
		return false
	}
	if !has("t-active", "active") || !has("t-exec", "active") || !has("t-waiting", "waiting") || !has("t-blocked", "blocked") || !has("t-finished", "finished") {
		t.Fatalf("missing candidates: %v", order)
	}
	for _, s := range got {
		if s.Task == "t-stale" {
			t.Fatalf("a stale task must not be suggested: %v", order)
		}
	}
	// Move the clock beyond the finished window: finished tasks drop out, the
	// open ones stay.
	f.svc.Now = func() time.Time { return now.Add(FinishedWindow + time.Hour) }
	for _, s := range f.svc.Suggest() {
		if s.Tier == TierFinished {
			t.Fatalf("finished task outside the window: %+v", s)
		}
	}
}

func TestSuggestIsBounded(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	f.svc.Now = func() time.Time { return now }
	for i := 0; i < MaxSuggestions+10; i++ {
		id := fmt.Sprintf("bulk-%03d", i)
		if err := f.svc.Store.WriteManifest(id, store.Manifest{Title: id, Lifecycle: "running", Condition: "active", HeartbeatAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.svc.Suggest(); len(got) != MaxSuggestions {
		t.Fatalf("suggestions = %d", len(got))
	}
}
