package tui

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

var update = flag.Bool("update", false, "rewrite golden screens")

var goldenSizes = [][2]int{{80, 24}, {120, 40}}

func checkGolden(t *testing.T, name string, s *Session) {
	t.Helper()
	for _, size := range goldenSizes {
		got := render(s, size[0], size[1])
		path := filepath.Join("testdata", name+"_"+strconv.Itoa(size[0])+"x"+strconv.Itoa(size[1])+".golden")
		if *update {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("missing golden %s (run with -update): %v", path, err)
		}
		if string(want) != got {
			t.Errorf("%s differs\n--- want\n%s--- got\n%s", path, want, got)
		}
	}
}

func TestGoldenScreens(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		checkGolden(t, "empty", newFixture(t).session())
	})
	t.Run("mixed10", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		checkGolden(t, "mixed10", f.session())
	})
	t.Run("mixed10_by_sender", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("g")
		checkGolden(t, "mixed10_by_sender", s)
	})
	t.Run("batch_review", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("a")
		checkGolden(t, "batch_review", s)
	})
	t.Run("banner_over_100", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < 21; i++ {
			for j := 0; j < 5; j++ {
				f.ask(time.Duration(i*5+j)*time.Minute, "agent:s"+string(rune('a'+i)), operator.Envelope{Type: "confirm", Title: "Question " + string(rune('a'+i)) + string(rune('a'+j)), Dedupe: string(rune('a' + j))})
			}
		}
		checkGolden(t, "banner_over_100", f.session())
	})
	t.Run("notice_at_80", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < 17; i++ {
			for j := 0; j < 5; j++ {
				f.ask(time.Duration(i*5+j)*time.Minute, "agent:s"+string(rune('a'+i)), operator.Envelope{Type: "confirm", Title: "Question", Dedupe: string(rune('a' + j))})
			}
		}
		checkGolden(t, "notice_at_80", f.session())
	})
	t.Run("long_title", func(t *testing.T) {
		f := newFixture(t)
		long := strings.Repeat("Should we really migrate the whole billing pipeline to the new queue before the freeze? ", 2)
		f.ask(time.Hour, "agent:with-a-rather-long-sender-name", operator.Envelope{Type: "confirm", Title: long, Detail: strings.Repeat("Background paragraph with many words. ", 12), Blocking: true, Task: "task-long-title", Dedupe: "long"})
		s := f.session()
		checkGolden(t, "long_title", s)
		s.keys("<Enter>")
		checkGolden(t, "long_title_detail", s)
	})
	t.Run("escape_title", func(t *testing.T) {
		f := newFixture(t)
		f.raw(time.Hour, "agent:a", "ask-agent-a-esc", "akagent.ask/v1 "+`{"type":"confirm","title":"\u001b[2J\u001b]0;pwned\u0007Click \u202egnp.exe","urgency":"normal","options":[{"key":"y","label":"yes"},{"key":"n","label":"no"}]}`)
		checkGolden(t, "escape_title", f.session())
	})
	t.Run("offline", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		f.err = errBoom
		f.at = fixtureNow.Add(30 * time.Second)
		s.Refresh()
		checkGolden(t, "offline", s)
	})
	t.Run("offline_first_load", func(t *testing.T) {
		f := newFixture(t)
		f.err = errBoom
		checkGolden(t, "offline_first_load", f.session())
	})
	t.Run("disabled", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		f.sw = operator.SwitchState{Reason: "marker file /home/op/.local/state/akagent/operator.disabled exists"}
		s.Refresh()
		checkGolden(t, "disabled", s)
	})
	t.Run("detail_confirm_approval", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("<Enter>")
		checkGolden(t, "detail_confirm", s)
		s.keys("2")
		checkGolden(t, "detail_confirm_picked", s)
	})
	t.Run("detail_poll", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("j<Enter>")
		checkGolden(t, "detail_poll", s)
	})
	t.Run("detail_provide", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("jj<Enter>")
		checkGolden(t, "detail_provide", s)
		s.keys("i/etc/keys/sign")
		checkGolden(t, "detail_provide_typing", s)
	})
	t.Run("detail_multi", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("jjjjj<Enter>1")
		checkGolden(t, "detail_multi", s)
	})
	t.Run("detail_text", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("jjjjjj<Enter>")
		checkGolden(t, "detail_text", s)
	})
	t.Run("detail_fyi", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("jjjjjjjj<Enter>")
		checkGolden(t, "detail_fyi", s)
	})
	t.Run("detail_secret", func(t *testing.T) {
		f := newFixture(t)
		f.raw(time.Hour, "agent:a", "ask-agent-a-sec", `akagent.ask/v1 {"type":"provide","kind":"blocked","title":"Paste the API token","urgency":"normal","blocking":true,"secret":true}`)
		s := f.session()
		s.keys("<Enter>")
		checkGolden(t, "detail_secret", s)
	})
	t.Run("help", func(t *testing.T) {
		f := newFixture(t)
		s := f.session()
		s.keys("?")
		checkGolden(t, "help", s)
	})
	t.Run("agent_environment", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.M.ReadOnly = "AKAGENT_TASK_ID"
		s.keys("2")
		checkGolden(t, "agent_environment", s)
	})
	t.Run("compose_to_sender", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("jjjm")
		checkGolden(t, "compose_prompt_empty", s)
		s.keys("Please hold off on the migration<C-j>until I reply")
		checkGolden(t, "compose_prompt", s)
		s.keys("<Enter>")
		checkGolden(t, "compose_sent", s)
	})
	t.Run("picker", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		f.recips = []Recipient{{Addr: "task:operator-inbox-compose", Label: "active task Operator inbox compose"}, {Addr: "task:pane-identity", Label: "active task Pane identity"}}
		s := f.session()
		s.keys("M")
		checkGolden(t, "picker", s)
		for i := range 36 {
			s.M.AddRecipients(append(s.M.discovered, Recipient{Addr: fmt.Sprintf("task:extra-%02d", i), Name: fmt.Sprintf("Extra task %02d", i)}))
		}
		s.keys("A<PgDn><PgDn><PgDn>")
		checkGolden(t, "picker_scrolled", s)
	})
	t.Run("picker_stale", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		live, stale := "workflow:v1:"+strings.Repeat("ea", 32), "workflow:v1:"+strings.Repeat("a0", 32)
		f.recips = []Recipient{
			{Addr: live, Name: "akagent dev", NameSource: "hc_name", Tag: TagListening, CLI: "Claude Code", Where: "hc t31", At: fixtureNow.Add(-5 * time.Second), AlsoRegistered: []string{stale}},
			{Addr: stale, Name: "akagent dev", NameSource: "hc_name", Tag: TagStale, Stale: true, StaleBy: live, CLI: "Claude Code", Where: "hc t31", At: fixtureNow.Add(-time.Minute)},
		}
		s := f.session()
		s.keys("M")
		checkGolden(t, "picker_stale_hidden", s)
		s.keys("A")
		checkGolden(t, "picker_stale_all", s)
	})
	t.Run("picker_empty_inbox", func(t *testing.T) {
		f := newFixture(t)
		s := f.session()
		s.keys("m")
		checkGolden(t, "picker_no_asks", s)
		s.keys("t")
		checkGolden(t, "address_prompt", s)
		s.keys("bad address<Enter>")
		checkGolden(t, "address_invalid", s)
	})
	t.Run("dismiss_blocking_confirm", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		s.keys("x")
		checkGolden(t, "dismiss_confirm", s)
		s.keys("<Esc><Enter>x")
		checkGolden(t, "dismiss_confirm_detail", s)
	})
	t.Run("send_failed_keeps_draft", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		s := f.session()
		f.sendErr = errBoom
		s.keys("mnot delivered<Enter>")
		checkGolden(t, "compose_failed", s)
	})
}
