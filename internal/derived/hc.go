package derived

import (
	"context"
	"encoding/json"
	"os"

	"github.com/akofink/akagent-cli/internal/store"
)

// HCTerminal is the part of `hc get --json` that liveness uses.
type HCTerminal struct {
	Address    string
	CreatedMS  int64
	State      string
	Foreground string
}

// ParseHCTerminal validates `hc get --json <terminal>` output for the named
// terminal. It reports false for anything that is not one well-formed record
// for that address, so malformed output is never read as evidence.
func ParseHCTerminal(output []byte, terminal string) (HCTerminal, bool) {
	var raw struct {
		Address   string `json:"address"`
		CreatedMS int64  `json:"created_ms"`
		State     string `json:"state"`
		FG        *struct {
			Name string `json:"name"`
		} `json:"foreground"`
	}
	if len(output) > 1<<20 || json.Unmarshal(output, &raw) != nil || raw.Address != terminal || raw.CreatedMS <= 0 || raw.State == "" {
		return HCTerminal{}, false
	}
	result := HCTerminal{Address: raw.Address, CreatedMS: raw.CreatedMS, State: raw.State}
	if raw.FG != nil {
		result.Foreground = raw.FG.Name
	}
	return result, true
}

// checkHC observes an execution bound to an hc terminal without a tmux pane.
// Live needs independent evidence: the bound terminal address still has the
// recorded creation time (not a reused address), hc reports it live, and its
// foreground program is still the one seen at begin. An unreachable or
// malformed hc (including an unknown terminal, which hc reports on stderr with a
// non-zero exit) is unknown, never live.
func checkHC(ctx context.Context, runner Runner, execution store.Execution) Finding {
	surface := "execution:" + execution.ID
	host, err := os.Hostname()
	if err != nil || host == "" || execution.Host == "" {
		return finding(surface, StateUnknown, "host_unavailable", "Verify the owning host externally")
	}
	if execution.Host != host {
		return finding(surface, StateUnknown, "remote_host", "Check the execution on its owning host")
	}
	output, err := runner.Run(ctx, "hc", "get", "--json", execution.HC.Terminal)
	if err != nil || ctx.Err() != nil {
		return finding(surface, StateUnknown, "hc_unavailable", "Check hc on the owning host")
	}
	terminal, ok := ParseHCTerminal(output, execution.HC.Terminal)
	if !ok {
		return finding(surface, StateUnknown, "hc_unavailable", "Check hc on the owning host")
	}
	if terminal.CreatedMS != execution.HC.CreatedMS {
		return finding(surface, StateMissing, "hc_terminal_reused", "The terminal address now names a different terminal; verify the attempt independently before closing its record")
	}
	switch terminal.State {
	case "live":
		if terminal.Foreground == execution.HC.Foreground {
			return finding(surface, StateCurrent, "live", "No execution action needed")
		}
		return finding(surface, StateUnknown, "foreground_changed", "The bound program is not in the foreground; verify the attempt independently")
	case "finished", "exited", "dead":
		return finding(surface, StateMissing, "hc_terminal_ended", "Verify the attempt independently before closing its record")
	default:
		return finding(surface, StateUnknown, "state_unavailable", "Verify the agent state on the owning terminal")
	}
}
