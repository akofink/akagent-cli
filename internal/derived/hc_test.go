package derived

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

type hcFixture struct {
	output string
	err    error
	args   *[]string
}

func (f hcFixture) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	*f.args = append([]string{name}, args...)
	return []byte(f.output), f.err
}

func TestHCCheck(t *testing.T) {
	host, _ := os.Hostname()
	rec := func(state, fg string, created int) string {
		return `{"address":"t9","created_ms":` + string(rune('0'+created)) + `00,"state":"` + state + `","foreground":{"name":"` + fg + `"}}`
	}
	for _, tc := range []struct {
		name, host, output, state, code string
		err                             error
	}{
		{"live", host, rec("live", "claude", 1), StateCurrent, "live", nil},
		{"shell foreground", host, rec("live", "zsh", 1), StateUnknown, "foreground_changed", nil},
		{"reused address", host, rec("live", "claude", 2), StateMissing, "hc_terminal_reused", nil},
		{"finished", host, rec("finished", "claude", 1), StateMissing, "hc_terminal_ended", nil},
		{"odd state", host, rec("paused", "claude", 1), StateUnknown, "state_unavailable", nil},
		{"hc failed", host, "", StateUnknown, "hc_unavailable", errors.New("exit 3")},
		{"malformed", host, "not json", StateUnknown, "hc_unavailable", nil},
		{"wrong address", host, `{"address":"t8","created_ms":100,"state":"live","foreground":{"name":"claude"}}`, StateUnknown, "hc_unavailable", nil},
		{"remote", host + "-other", rec("live", "claude", 1), StateUnknown, "remote_host", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			exec := store.Execution{ID: "attempt", Host: tc.host, HC: &store.HCBinding{Terminal: "t9", CreatedMS: 100, Foreground: "claude"}}
			got := checkHC(context.Background(), hcFixture{tc.output, tc.err, &args}, exec)
			expect(t, got, tc.state, tc.code)
			if tc.host == host && (len(args) != 4 || args[0] != "hc" || args[3] != "t9") {
				t.Fatalf("args %v", args)
			}
		})
	}
}

func TestHCBoundExecutionSkipsTmux(t *testing.T) {
	host, _ := os.Hostname()
	var args []string
	snapshot := Snapshot{TaskID: "task", Task: store.Manifest{Lifecycle: "created"}, Executions: []store.Execution{{ID: "a", Host: host, HC: &store.HCBinding{Terminal: "t9", CreatedMS: 100, Foreground: "claude"}}}}
	runner := hcFixture{output: `{"address":"t9","created_ms":100,"state":"live","foreground":{"name":"claude"}}`, args: &args}
	expect(t, Check(snapshot, runner, Options{}).Executions[0], StateCurrent, "live")
	if args[0] != "hc" {
		t.Fatalf("contacted %v", args)
	}
}
