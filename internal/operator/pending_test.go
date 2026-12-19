package operator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

func TestDashboardPendingCacheObservesArrivalAckAndIngest(t *testing.T) {
	f := newFixture(t)
	s := f.svc
	s.Pending = &PendingInbox{}
	ask := f.ask(t, "agent:one", confirm("first"))
	checkList := func(want string) {
		t.Helper()
		res, err := s.List()
		if err != nil || (want == "" && res.Open != 0) || (want != "" && (res.Open != 1 || res.Items[0].ID != want)) {
			t.Fatalf("list = %+v, %v; want %q", res, err, want)
		}
	}
	checkList(ask.ID)
	firstScan := s.Pending.scannedAt
	f.now = f.now.Add(time.Second)
	checkList(ask.ID)
	if s.Pending.scannedAt != firstScan {
		t.Fatal("an idle poll rescanned unchanged message history")
	}
	// Use a separate store instance, as another process would.
	writer, err := store.OpenAt(s.Store.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := writer.AcknowledgeMessage(s.Address, ask.ID, s.Address, f.now); err != nil {
		t.Fatal(err)
	}
	checkList("")
	ask = f.ask(t, "agent:two", confirm("new ask"))
	if _, _, err := writer.CreateMessage(store.Message{ID: "conversation", To: s.Address, From: "agent:three", Text: "new thread message", CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	checkList(ask.ID)
	threads, err := s.Threads()
	if err != nil || threads.Unread != 1 || len(threads.Threads) != 1 {
		t.Fatalf("threads = %+v, %v", threads, err)
	}
	msg, err := writer.ReadMessage(s.Address, "conversation")
	if err != nil || msg.AckedAt == nil {
		t.Fatalf("ingested message readback = %+v, %v", msg, err)
	}
	checkList(ask.ID)
}

func TestDashboardPendingCacheStillExpiresAsks(t *testing.T) {
	f := newFixture(t)
	s := f.svc
	s.Pending = &PendingInbox{}
	ask := confirm("expires before the next full scan")
	ask.Blocking = true
	ask.Default = "n"
	ask.Expires = f.now.Add(10 * time.Second).Format(time.RFC3339)
	res := f.ask(t, "agent:one", ask)
	if list, err := s.List(); err != nil || list.Open != 1 {
		t.Fatalf("initial list = %+v, %v", list, err)
	}
	f.now = f.now.Add(10 * time.Second)
	if list, err := s.List(); err != nil || list.Open != 0 || list.Expired != 1 {
		t.Fatalf("expired list = %+v, %v", list, err)
	}
	if msg, err := s.Store.ReadMessage("agent:one", "exp-"+res.ID); err != nil || msg.ReplyTo != res.ID {
		t.Fatalf("expiry reply = %+v, %v", msg, err)
	}
}

func TestDashboardPendingCacheRevalidatesInPlaceEdits(t *testing.T) {
	f := newFixture(t)
	s := f.svc
	s.Pending = &PendingInbox{}
	f.ask(t, "agent:one", confirm("seed"))
	if _, _, err := s.pendingMessages(); err != nil {
		t.Fatal(err)
	}
	stamp := s.Store.MessagesStamp()
	paths, err := filepath.Glob(filepath.Join(s.Store.Root(), "messages", "*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("message paths = %v, %v", paths, err)
	}
	if err := os.WriteFile(paths[0], []byte("not JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stamp != s.Store.MessagesStamp() {
		t.Fatal("fixture did not preserve the directory stamp")
	}
	f.now = f.now.Add(pendingRescan - time.Second)
	if _, _, err := s.pendingMessages(); err != nil {
		t.Fatalf("stable batch should be reused until rescan: %v", err)
	}
	f.now = f.now.Add(time.Second)
	if _, _, err := s.pendingMessages(); err == nil {
		t.Fatal("periodic revalidation missed the malformed record")
	}
	if !s.Pending.scannedAt.IsZero() {
		t.Fatal("a failed scan must not seed the cache")
	}
}
