package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// adapter builds a throwaway agent-workflow state directory.
type adapter struct {
	t    *testing.T
	home string
	now  time.Time
}

func newAdapter(t *testing.T, now time.Time) *adapter {
	t.Helper()
	return &adapter{t: t, home: filepath.Join(t.TempDir(), "agent-workflow"), now: now}
}

type rcv struct {
	addr, cli, host, state, wake, session, domain, root string
	pid, cliPID                                         int
	age, ttl                                            time.Duration // age since updated; time until expiry
	noWake                                              bool
	mtimeAge                                            time.Duration
	hcTerm, kind, forkSource                            string
}

func (a *adapter) receiver(r rcv) string {
	a.t.Helper()
	if r.root == "" {
		r.root = "root-" + r.addr[len(r.addr)-6:]
	}
	if r.state == "" {
		r.state = "ready"
	}
	if r.host == "" {
		r.host = "akwin"
	}
	if r.ttl == 0 {
		r.ttl = time.Minute
	}
	sum := sha256.Sum256([]byte(r.addr))
	root := filepath.Join(a.home, "v1", "inst", r.root)
	dir := filepath.Join(root, "receivers", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.t.Fatal(err)
	}
	domain := r.domain
	if domain == "" {
		domain = "interactive:" + r.session
	}
	meta, _ := json.Marshal(map[string]any{"schema": 1, "store_schema": 2, "host": r.host, "domain": domain})
	if err := os.WriteFile(filepath.Join(root, "workflow-root.json"), meta, 0o600); err != nil {
		a.t.Fatal(err)
	}
	rec := map[string]any{"schema": 1, "adapter": "agent-inbox-mcp/1", "client": map[string]any{"name": "claude-code", "title": "Claude Code"}, "recipient": r.addr, "host": r.host, "pid": r.pid, "cli_pid": r.cliPID, "session": r.session, "mode": "unattended", "state": r.state,
		"updated_at": a.now.Add(-r.age).UnixMilli(), "expires_at": a.now.Add(r.ttl).UnixMilli()}
	if r.hcTerm != "" {
		rec["hc_terminal"] = r.hcTerm
	}
	if r.kind != "" {
		rec["session_kind"] = r.kind
	}
	if r.forkSource != "" {
		rec["fork_source_session"] = r.forkSource
	}
	if r.cli != "" {
		rec["cli"] = r.cli
	} else {
		rec["pi_version"] = "1.0"
	}
	if !r.noWake {
		w := r.wake
		if w == "" {
			w = "ready"
		}
		rec["wake"] = map[string]any{"state": w}
	}
	data, _ := json.Marshal(rec)
	p := filepath.Join(dir, "gen-1.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		a.t.Fatal(err)
	}
	mt := a.now.Add(-r.mtimeAge)
	if err := os.Chtimes(p, mt, mt); err != nil {
		a.t.Fatal(err)
	}
	return p
}

func (a *adapter) finder(alive ...int) *ListenerFinder {
	set := map[int]bool{}
	for _, p := range alive {
		set[p] = true
	}
	return &ListenerFinder{Home: a.home, Now: func() time.Time { return a.now }, PIDAlive: func(p int) bool { return set[p] }, Host: "akwin", HC: func(args ...string) ([]byte, error) { return nil, os.ErrNotExist }}
}

func hashAddress(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "workflow:v1:" + hex.EncodeToString(sum[:])
}

func TestListenersTagLiveReceiversAndExplainTheRest(t *testing.T) {
	f := newFixture(t)
	now := f.now
	ad := newAdapter(t, now)
	live := hashAddress("live")
	ad.receiver(rcv{addr: live, cli: "claude", session: "8c33ee08-aaaa", pid: 100, cliPID: 90, age: 10 * time.Second})
	ad.receiver(rcv{addr: hashAddress("dead"), cli: "codex", session: "dead0001", pid: 101, age: time.Minute})
	ad.receiver(rcv{addr: hashAddress("expired"), cli: "claude", session: "exp00001", pid: 102, ttl: -time.Second})
	ad.receiver(rcv{addr: hashAddress("unavail"), cli: "claude", session: "una00001", pid: 103, state: "unavailable"})
	ad.receiver(rcv{addr: hashAddress("elsewhere"), cli: "claude", session: "else0001", pid: 104, host: "other"})
	ad.receiver(rcv{addr: hashAddress("ancient"), cli: "claude", session: "anc00001", pid: 105, mtimeAge: 2 * time.Hour})
	ls, rep := ad.finder(100, 102, 103, 104, 105).Find(f.svc.Store)
	if rep.Absent || rep.Malformed != 0 {
		t.Fatalf("report = %+v", rep)
	}
	got := map[string]Listener{}
	for _, l := range ls {
		got[l.Addr] = l
	}
	if _, ok := got[hashAddress("ancient")]; ok {
		t.Fatal("a receiver file untouched for hours is not even read")
	}
	check := func(name string, listening bool, why string) {
		t.Helper()
		l, ok := got[hashAddress(name)]
		if !ok || l.Listening != listening || (why != "" && !strings.Contains(l.Why, why)) {
			t.Fatalf("%s = %+v", name, l)
		}
	}
	check("live", true, "")
	check("dead", false, "process is gone")
	check("expired", false, "expired")
	check("unavail", false, "unavailable")
	check("elsewhere", false, "another host")
	if ls[0].Addr != live {
		t.Fatalf("the listening receiver sorts first: %+v", ls[0])
	}
	if l := got[live]; l.CLI != "Claude Code" || l.Name != "Claude Code 8c33ee08" || l.NameSource != "cli" || l.WakeHeld() {
		t.Fatalf("live = %+v", l)
	}
}

func TestListenersWakeHeldStatesAndPi(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	for i, w := range []string{"ready", "woke", "busy_or_paused", "deferred", "unarmed", "unsupported", "gate_unavailable"} {
		ad.receiver(rcv{addr: hashAddress(w), cli: "claude", session: "s" + w, pid: 200 + i, wake: w})
	}
	ad.receiver(rcv{addr: hashAddress("pi"), session: "pi-sess-1", pid: 300, noWake: true})
	ls, _ := ad.finder(200, 201, 202, 203, 204, 205, 206, 300).Find(f.svc.Store)
	held := map[string]bool{}
	for _, l := range ls {
		held[l.Wake] = l.WakeHeld()
		if l.CLI == "Pi" && (l.Wake != "" || l.WakeHeld()) {
			t.Fatalf("a receiver without a wake state must not claim one: %+v", l)
		}
	}
	for w, want := range map[string]bool{"ready": false, "woke": false, "busy_or_paused": true, "deferred": true, "unarmed": true, "unsupported": true, "gate_unavailable": true, "": false} {
		if held[w] != want {
			t.Fatalf("wake %q held = %v, want %v", w, held[w], want)
		}
	}
}

func TestListenersAbsentRootAndMalformedFilesDegrade(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	ls, rep := ad.finder().Find(f.svc.Store)
	if len(ls) != 0 || !rep.Absent {
		t.Fatalf("absent root = %+v %+v", ls, rep)
	}
	recs, rep := f.svc.Recipients(ad.finder())
	if len(recs) != 0 || !rep.Absent {
		t.Fatalf("recipients without adapter = %+v", recs)
	}
	good := ad.receiver(rcv{addr: hashAddress("good"), cli: "claude", session: "good0001", pid: 1})
	_ = good
	bad := ad.receiver(rcv{addr: hashAddress("bad"), cli: "claude", session: "bad00001", pid: 2})
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := ad.receiver(rcv{addr: hashAddress("empty"), cli: "claude", session: "emp00001", pid: 3})
	if err := os.WriteFile(empty, []byte(`{"recipient":"bad address"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ls, rep = ad.finder(1).Find(f.svc.Store)
	if rep.Malformed != 2 || len(ls) != 1 || !ls[0].Listening {
		t.Fatalf("malformed handling = %+v %+v", ls, rep)
	}
}

func TestListenerNamesComeFromVerifiedTaskAndSessionRecordsOnly(t *testing.T) {
	f := newFixture(t)
	st := f.svc.Store
	if err := st.WriteManifest("task-a", store.Manifest{Title: "Build pipeline worker", Lifecycle: "running", Condition: "active", HeartbeatAt: f.now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateExecution("task-a", store.Execution{ID: "exec-a", TaskID: "task-a", Label: "external", Target: "external", Lifecycle: "created", Condition: "active", SessionReferences: []store.SessionReference{{Tool: "claude", SessionID: "sess-known"}}}, nil); err != nil {
		t.Fatal(err)
	}
	ad := newAdapter(t, f.now)
	verified := AddressOf("akwin", "task-a", "exec-a")
	ad.receiver(rcv{addr: verified, cli: "claude", session: "zzz", pid: 1, domain: "task-a"})
	// Same domain, but an address that is not the hash of any known execution:
	// the task title must NOT be borrowed.
	ad.receiver(rcv{addr: hashAddress("forged"), cli: "codex", session: "forged01", pid: 2, domain: "task-a"})
	// A session reference match.
	ad.receiver(rcv{addr: hashAddress("by-session"), cli: "claude", session: "sess-known", pid: 3})
	ls, _ := ad.finder(1, 2, 3).Find(st)
	byAddr := map[string]Listener{}
	for _, l := range ls {
		byAddr[l.Addr] = l
	}
	if l := byAddr[verified]; l.Name != "Build pipeline worker" || l.NameSource != "task" || l.TaskID != "task-a" || l.ExecutionID != "exec-a" {
		t.Fatalf("verified = %+v", l)
	}
	if l := byAddr[hashAddress("forged")]; l.TaskID != "" || l.Name != "Codex forged01" || l.NameSource != "cli" {
		t.Fatalf("an unverifiable address must not be mapped: %+v", l)
	}
	if l := byAddr[hashAddress("by-session")]; l.TaskID != "task-a" || l.Name != "Build pipeline worker" {
		t.Fatalf("session mapping = %+v", l)
	}
}

func TestRecipientsRankListeningFirstAndTagEverything(t *testing.T) {
	f := newFixture(t)
	st := f.svc.Store
	f.svc.Now = func() time.Time { return f.now }
	for _, id := range []string{"t-active", "t-done", "t-mapped"} {
		cond, life := "active", "running"
		if id == "t-done" {
			cond, life = "none", "finished"
		}
		if err := st.WriteManifest(id, store.Manifest{Title: "Job " + id, Lifecycle: life, Condition: cond, HeartbeatAt: f.now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.CreateExecution("t-mapped", store.Execution{ID: "e1", TaskID: "t-mapped", Label: "external", Target: "external", Lifecycle: "created", Condition: "active"}, nil); err != nil {
		t.Fatal(err)
	}
	ad := newAdapter(t, f.now)
	ad.receiver(rcv{addr: AddressOf("akwin", "t-mapped", "e1"), cli: "claude", session: "m1", pid: 1, domain: "t-mapped", age: time.Minute, wake: "unarmed"})
	ad.receiver(rcv{addr: hashAddress("recent"), cli: "codex", session: "recent01", pid: 2, age: 5 * time.Second})
	ad.receiver(rcv{addr: hashAddress("older"), cli: "claude", session: "older001", pid: 3, age: 20 * time.Second})
	recs, _ := f.svc.Recipients(ad.finder(1, 2, 3))
	var order []string
	for _, r := range recs {
		if (r.Tag == TagListening) != r.Listening {
			t.Fatalf("tag and flag disagree: %+v", r)
		}
		order = append(order, r.Tag+":"+r.Name)
	}
	want := []string{"listening:Codex recent01", "listening:Claude Code older001", "listening:Job t-mapped"}
	for i, w := range want {
		if order[i] != w {
			t.Fatalf("order = %v", order)
		}
	}
	// Convention entries follow, all no listener; the mapped task has no
	// convention duplicate, and the finished task still appears, last.
	rest := order[3:]
	if len(rest) != 2 || rest[0] != "no listener:Job t-active" || rest[1] != "no listener:Job t-done" {
		t.Fatalf("rest = %v", rest)
	}
	if !recs[2].WakeHeld || recs[0].WakeHeld {
		t.Fatalf("wake flags = %+v", recs)
	}
	for _, r := range recs[3:] {
		if r.Addr != "task:"+r.Task || r.Source != "task-convention" {
			t.Fatalf("convention entry = %+v", r)
		}
	}
}

func TestRecipientsGroupLiveProcessAndKeepOlderAddresses(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	newest, older, expired := hashAddress("newest"), hashAddress("older"), hashAddress("expired")
	ad.receiver(rcv{addr: newest, pid: 1, cliPID: 55})
	ad.receiver(rcv{addr: older, pid: 2, cliPID: 55, age: time.Second})
	ad.receiver(rcv{addr: expired, pid: 3, cliPID: 55, age: time.Minute, ttl: -time.Second})
	ad.receiver(rcv{addr: hashAddress("remote"), host: "other", pid: 4, cliPID: 55})
	ad.receiver(rcv{addr: hashAddress("unknown pid"), pid: 5})
	fd := ad.finder(1, 2, 3, 4, 5)
	rows, _ := f.svc.Recipients(fd)
	if len(rows) != 2 {
		t.Fatalf("grouped rows = %+v", rows)
	}
	var aliases []string
	for _, row := range rows {
		if row.Addr == newest {
			aliases = row.AlsoRegistered
		}
	}
	if len(aliases) != 2 || aliases[0] != older || aliases[1] != expired {
		t.Fatalf("older registrations = %v", aliases)
	}
	if old := f.svc.RecipientIndex(fd)[expired]; old.Addr != expired || old.Listening {
		t.Fatalf("expired address lookup = %+v", old)
	}
}

func TestHCWherePathNamesTabless(t *testing.T) {
	type tm struct{ name, tab, parent string }
	all := map[string]*tm{
		"t41": {"", "tab1", ""},
		"t44": {"wake-confirm", "", "t41"},
		"t45": {"wake-probe", "", "t44"},
		"t50": {"loop-a", "", "t51"},
		"t51": {"loop-b", "", "t50"},
		"t60": {"own", "tab2", "t41"},
	}
	f := func(x *tm) (string, string, string) { return x.name, x.tab, x.parent }
	for addr, want := range map[string]string{
		"t41": "dev / 🐙",
		"t44": "dev / 🐙 / wake-confirm",
		"t45": "dev / 🐙 / wake-confirm / wake-probe",
		"t50": "dev / 🐙 / loop-b / loop-a",
		"t60": "dev / 🐙",
		"t99": "dev / 🐙",
	} {
		if got := hcWherePath("dev / 🐙", addr, all, f); got != want {
			t.Errorf("%s = %q, want %q", addr, got, want)
		}
	}
}

func TestWhereAppendsHCNamesInListing(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	ad.receiver(rcv{addr: hashAddress("a"), cli: "claude", session: "a0000001", pid: 1, cliPID: 4242})
	fd := ad.finder(1)
	fd.HC = func(args ...string) ([]byte, error) {
		switch {
		case args[0] == "ls":
			return []byte(`{"terminals":[{"address":"t44","state":"live"},{"address":"t45","state":"live"}]}`), nil
		case args[1] == "t44":
			return []byte(`{"foreground":{"pid":4000},"name":"wake-confirm","parent":"t41","labels":{"where":"dev / 🐙"}}`), nil
		case args[1] == "t45":
			return []byte(`{"foreground":{"pid":4242},"name":"wake-probe","parent":"t44","labels":{"where":"dev / 🐙"}}`), nil
		}
		return nil, os.ErrNotExist
	}
	ls, _ := fd.Find(f.svc.Store)
	for _, l := range ls {
		if l.Session == "a0000001" && l.Where != "hc t45 (dev / 🐙 / wake-confirm / wake-probe)" {
			t.Fatalf("where = %q", l.Where)
		}
	}
}

func TestWhereComesFromHCAndIsCached(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	ad.receiver(rcv{addr: hashAddress("a"), cli: "claude", session: "a0000001", pid: 1, cliPID: 4242})
	ad.receiver(rcv{addr: hashAddress("b"), cli: "claude", session: "b0000001", pid: 2, cliPID: 9999})
	calls := 0
	fd := ad.finder(1, 2)
	fd.HC = func(args ...string) ([]byte, error) {
		calls++
		switch args[0] {
		case "ls":
			return []byte(`{"terminals":[{"address":"t31","state":"live","where":"dev / inbox"},{"address":"akmac/t1","state":"live"},{"address":"t9","state":"finished"}]}`), nil
		case "get":
			return []byte(`{"title":"Operator inbox UI for akagent","foreground":{"pid":4242},"labels":{"where":"dev / inbox","herdr.tab":"inbox"}}`), nil
		}
		return nil, os.ErrNotExist
	}
	ls, _ := fd.Find(f.svc.Store)
	wheres := map[string]string{}
	for _, l := range ls {
		wheres[l.Session] = l.Where
		if l.Session == "a0000001" && (l.Name != "Operator inbox UI for akagent" || l.NameSource != "hc") {
			t.Fatalf("hc title = %+v", l)
		}
	}
	if wheres["a0000001"] != "hc t31 (dev / inbox)" || wheres["b0000001"] != "" {
		t.Fatalf("where = %v", wheres)
	}
	first := calls
	fd.Find(f.svc.Store)
	if calls != first {
		t.Fatalf("hc was spawned again within the cache window: %d -> %d", first, calls)
	}
	// hc missing: no Where, no failure.
	fd2 := ad.finder(1, 2)
	ls, _ = fd2.Find(f.svc.Store)
	for _, l := range ls {
		if l.Where != "" {
			t.Fatalf("where without hc = %+v", l)
		}
	}
}

func TestDeliveryStateTransitions(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	to := hashAddress("agent")
	res, err := f.svc.Send(SendInput{To: to, Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	fd := ad.finder()
	st, err := f.svc.Delivery(fd, res.ID, to)
	if err != nil || st.State != StateQueued {
		t.Fatalf("queued = %+v %v", st, err)
	}
	// The adapter writes a consumed marker when the receiver reads the message.
	idSum := sha256.Sum256([]byte(res.ID))
	toSum := sha256.Sum256([]byte(to))
	dir := filepath.Join(ad.home, "v1", "inst", "dom", "consumed", hex.EncodeToString(toSum[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(30 * time.Second)
	marker := filepath.Join(dir, hex.EncodeToString(idSum[:])+".json")
	if err := os.WriteFile(marker, []byte(`{"schema":1,"id":"`+res.ID+`","consumed_at":`+itoa(at.UnixMilli())+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = f.svc.Delivery(fd, res.ID, to)
	if err != nil || st.State != StateConsumed || !st.At.Equal(at) {
		t.Fatalf("consumed = %+v %v", st, err)
	}
	// A garbled marker still means consumed-or-queued, never an error.
	if err := os.WriteFile(marker, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err = f.svc.Delivery(fd, res.ID, to); err != nil || st.State != StateQueued {
		t.Fatalf("garbled marker = %+v %v", st, err)
	}
	// The recipient acknowledges: handled.
	if _, _, err := f.svc.Store.AcknowledgeMessage(to, res.ID, to, f.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	st, err = f.svc.Delivery(fd, res.ID, to)
	if err != nil || st.State != StateHandled {
		t.Fatalf("handled = %+v %v", st, err)
	}
	// A task:<id> address has no consumed marker lookup and stays queued.
	res2, _ := f.svc.Send(SendInput{To: "task:abc", Text: "anyone?"})
	if st, err := f.svc.Delivery(fd, res2.ID, "task:abc"); err != nil || st.State != StateQueued {
		t.Fatalf("task address = %+v %v", st, err)
	}
	if _, err := f.svc.Delivery(fd, "op-missing", to); err == nil {
		t.Fatal("an unknown message must be an error")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestHCNameOutranksTaskTitleAndIsNeutralized(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	ad.receiver(rcv{addr: hashAddress("a"), cli: "claude", session: "a0000001", pid: 1, cliPID: 4242})
	ad.receiver(rcv{addr: hashAddress("b"), cli: "claude", session: "b0000001", pid: 2, cliPID: 4343})
	ad.receiver(rcv{addr: hashAddress("c"), cli: "claude", session: "c0000001", pid: 3, cliPID: 4444})
	fd := ad.finder(1, 2, 3)
	fd.HC = func(args ...string) ([]byte, error) {
		switch args[0] {
		case "ls":
			return []byte(`{"terminals":[{"address":"t1","state":"live"},{"address":"t2","state":"live"},{"address":"t3","state":"live"}]}`), nil
		case "get":
			switch args[1] {
			case "t1":
				return []byte(`{"name":"adoption","title":"Operator adoption defaults","foreground":{"pid":4242}}`), nil
			case "t2":
				return []byte(`{"name":"","title":"Only a title","foreground":{"pid":4343}}`), nil
			default:
				return []byte(`{"name":"evil\u001b[31m` + strings.Repeat("x", 200) + `","foreground":{"pid":4444}}`), nil
			}
		}
		return nil, os.ErrNotExist
	}
	ls, _ := fd.Find(f.svc.Store)
	by := map[string]Listener{}
	for _, l := range ls {
		by[l.Session] = l
	}
	if l := by["a0000001"]; l.Name != "adoption" || l.NameSource != "hc_name" || l.HCTitle != "Operator adoption defaults" {
		t.Fatalf("a = %+v", l)
	}
	if l := by["b0000001"]; l.Name != "Only a title" || l.NameSource != "hc" || l.HCName != "" {
		t.Fatalf("empty hc name must fall through: %+v", l)
	}
	l := by["c0000001"]
	if strings.ContainsRune(l.Name, 0x1b) || len([]rune(l.Name)) > 67 || l.NameSource != "hc_name" {
		t.Fatalf("hostile name not neutralized: %q", l.Name)
	}
}

func TestThreadNameUsesLiveHCNameThroughOneFunction(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	addr := hashAddress("adopt")
	ad.receiver(rcv{addr: addr, cli: "claude", session: "a0000001", pid: 1, cliPID: 4242})
	fd := ad.finder(1)
	fd.HC = func(args ...string) ([]byte, error) {
		if args[0] == "ls" {
			return []byte(`{"terminals":[{"address":"t1","state":"live"}]}`), nil
		}
		return []byte(`{"name":"adoption","title":"Operator adoption defaults","foreground":{"pid":4242}}`), nil
	}
	f.deliver(t, addr, "m1", mustMsg(t, MsgEnvelope{Name: "Ruby", Text: "hi"}), "")
	f.svc.Finder = fd
	tl, err := f.svc.Threads()
	if err != nil {
		t.Fatal(err)
	}
	n := tl.Threads[0].Name
	if n.Display != "adoption" || n.Source != "hc_name" || n.Raw != addr || n.Candidates.HCName != "adoption" {
		t.Fatalf("list name = %+v", n)
	}
	v, err := f.svc.Thread(tl.Threads[0].ID, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if v.Summary.Name.Display != n.Display || v.Summary.Name.Full != "adoption (Operator adoption defaults)" {
		t.Fatalf("header name differs from list: %+v", v.Summary.Name)
	}
	// Without a finder the recorded sender name is unchanged.
	f.svc.Finder = nil
	tl, _ = f.svc.Threads()
	if tl.Threads[0].Name.Display != "Ruby" {
		t.Fatalf("name = %+v", tl.Threads[0].Name)
	}
}

func hcFake(calls *int) func(args ...string) ([]byte, error) {
	return func(args ...string) ([]byte, error) {
		if calls != nil {
			*calls++
		}
		switch args[0] {
		case "ls":
			return []byte(`{"terminals":[{"address":"t31","state":"live"},{"address":"t32","state":"live"}]}`), nil
		case "get":
			if args[1] == "t32" {
				return []byte(`{"name":"other work","foreground":{"pid":7777}}`), nil
			}
			return []byte(`{"name":"akagent dev","title":"title","foreground":{"pid":4242},"labels":{"where":"dev / inbox"}}`), nil
		}
		return nil, os.ErrNotExist
	}
}

func TestCollapseBackgroundForkKeepsOneRowPerTerminal(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	stale, live := hashAddress("stale"), hashAddress("live")
	// The stale attached client matches only by foreground pid (older adapter);
	// its record looks newer than the fork's.
	ad.receiver(rcv{addr: stale, cli: "claude", session: "old00001", pid: 1, cliPID: 4242})
	ad.receiver(rcv{addr: live, cli: "claude", session: "new00001", pid: 2, cliPID: 5555, age: time.Second, hcTerm: "t31", kind: "bg", forkSource: "old00001"})
	fd := ad.finder(1, 2)
	fd.HC = hcFake(nil)
	ls, _ := fd.Find(f.svc.Store)
	byAddr := map[string]Listener{}
	for _, l := range ls {
		byAddr[l.Addr] = l
	}
	if l := byAddr[live]; l.Superseded || l.Name != "akagent dev" || l.Where != "hc t31 (dev / inbox / akagent dev)" || l.HCTerminal != "t31" || len(l.AlsoRegistered) != 1 || l.AlsoRegistered[0] != stale {
		t.Fatalf("survivor = %+v", l)
	}
	if l := byAddr[stale]; !l.Superseded || l.SupersededBy != live || !l.Listening {
		t.Fatalf("stale = %+v", l)
	}
	rows, _ := f.svc.Recipients(fd)
	var tags []string
	for _, r := range rows {
		tags = append(tags, r.Tag)
	}
	if len(rows) != 2 || rows[0].Addr != live || rows[0].Name != "akagent dev" || rows[0].Where == "" || rows[1].Addr != stale || !rows[1].Stale || rows[1].Tag != TagStale || rows[1].StaleBy != live {
		t.Fatalf("rows = %+v (%v)", rows, tags)
	}
	if len(rows[0].AlsoRegistered) != 1 || rows[0].AlsoRegistered[0] != stale {
		t.Fatalf("also = %v", rows[0].AlsoRegistered)
	}
	// The stale address is still known, for typing it with t.
	if idx := f.svc.RecipientIndex(fd)[stale]; idx.Addr != stale || !idx.Superseded {
		t.Fatalf("index = %+v", idx)
	}
}

func TestCollapseNewestWinsWithoutForkAndNeverCrossesTerminalsOrHosts(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	a, b := hashAddress("a"), hashAddress("b")
	other, noTerm, remote, expired := hashAddress("other"), hashAddress("noterm"), hashAddress("remote"), hashAddress("expired")
	ad.receiver(rcv{addr: a, cli: "claude", session: "a0000001", pid: 1, cliPID: 11, hcTerm: "t31", age: 5 * time.Second})
	ad.receiver(rcv{addr: b, cli: "claude", session: "b0000001", pid: 2, cliPID: 12, hcTerm: "akwin/t31", age: time.Second})
	ad.receiver(rcv{addr: other, cli: "claude", session: "c0000001", pid: 3, cliPID: 13, hcTerm: "t32"})
	ad.receiver(rcv{addr: noTerm, cli: "claude", session: "d0000001", pid: 4, cliPID: 14})
	ad.receiver(rcv{addr: remote, cli: "claude", session: "e0000001", host: "other", pid: 5, cliPID: 15, hcTerm: "t31"})
	ad.receiver(rcv{addr: expired, cli: "claude", session: "f0000001", pid: 6, cliPID: 16, hcTerm: "t31", ttl: -time.Second})
	fd := ad.finder(1, 2, 3, 4, 5, 6)
	fd.HC = hcFake(nil)
	ls, _ := fd.Find(f.svc.Store)
	got := map[string]Listener{}
	for _, l := range ls {
		got[l.Addr] = l
	}
	if !got[a].Superseded || got[a].SupersededBy != b {
		t.Fatalf("older on t31 = %+v", got[a])
	}
	for name, addr := range map[string]string{"newest": b, "other terminal": other, "no terminal": noTerm, "other host": remote, "expired": expired} {
		if got[addr].Superseded {
			t.Fatalf("%s was collapsed: %+v", name, got[addr])
		}
	}
	if got[noTerm].HCTerminal != "" {
		t.Fatalf("no-terminal receiver got %q", got[noTerm].HCTerminal)
	}
}

func TestCollapseForkSourceBeatsNewerRecordAndCycleStillKeepsOne(t *testing.T) {
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	old, fork := hashAddress("old"), hashAddress("fork")
	ad.receiver(rcv{addr: old, cli: "claude", session: "s-old", pid: 1, cliPID: 11, hcTerm: "t31"})
	ad.receiver(rcv{addr: fork, cli: "claude", session: "s-fork", pid: 2, cliPID: 12, hcTerm: "t31", age: time.Minute, forkSource: "s-old"})
	ls, _ := ad.finder(1, 2).Find(f.svc.Store)
	for _, l := range ls {
		if (l.Addr == old) != l.Superseded {
			t.Fatalf("fork source rule: %+v", l)
		}
	}
	// A cycle (each claims the other as its source) still keeps exactly one row.
	ad2 := newAdapter(t, f.now)
	ad2.receiver(rcv{addr: old, cli: "claude", session: "s-old", pid: 1, cliPID: 11, hcTerm: "t31", forkSource: "s-fork"})
	ad2.receiver(rcv{addr: fork, cli: "claude", session: "s-fork", pid: 2, cliPID: 12, hcTerm: "t31", age: time.Minute, forkSource: "s-old"})
	ls, _ = ad2.finder(1, 2).Find(f.svc.Store)
	superseded := 0
	for _, l := range ls {
		if l.Superseded {
			superseded++
		}
	}
	if superseded != 1 {
		t.Fatalf("cycle superseded %d rows", superseded)
	}
}

func TestReceiverTerminalFieldsAreValidatedAndNeutralized(t *testing.T) {
	cases := map[string]string{"t31": "t31", "akwin/t31": "t31", "AKWIN.local/t31": "t31", "mac/t1": "mac/t1", "": "", "a b": "", "t31\x1b[31m": "", "/t1": "", "m/": "", "a/b/c": "", strings.Repeat("x", 90): ""}
	for in, want := range cases {
		if got := cleanTerminal(in, "akwin", "akwin"); got != want {
			t.Errorf("cleanTerminal(%q) = %q, want %q", in, got, want)
		}
	}
	f := newFixture(t)
	ad := newAdapter(t, f.now)
	ad.receiver(rcv{addr: hashAddress("x"), cli: "claude", session: "x0000001", pid: 1, cliPID: 11, hcTerm: "bad term", kind: "bg\x1b[2Jxx", forkSource: "src\nline"})
	ls, _ := ad.finder(1).Find(f.svc.Store)
	if len(ls) != 1 || ls[0].HCTerminal != "" || strings.ContainsAny(ls[0].SessionKind+ls[0].ForkSource, "\x1b\n") {
		t.Fatalf("listener = %+v", ls)
	}
	// An old receiver with none of the fields behaves as before.
	ad.receiver(rcv{addr: hashAddress("y"), cli: "claude", session: "y0000001", pid: 2, cliPID: 12})
	ls, _ = ad.finder(1, 2).Find(f.svc.Store)
	for _, l := range ls {
		if l.Superseded || len(l.AlsoRegistered) != 0 {
			t.Fatalf("legacy receiver collapsed: %+v", l)
		}
	}
}
