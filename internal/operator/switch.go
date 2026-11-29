package operator

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// SwitchEnv set to off, 0, false, no, or disabled turns the operator feature off.
	SwitchEnv = "AKAGENT_OPERATOR"
	// MarkerFile in the state root turns the operator feature off.
	MarkerFile = "operator.disabled"
)

// SwitchState describes whether the operator feature is available.
type SwitchState struct {
	Enabled bool
	Reason  string
	Marker  string
}

// CheckSwitch evaluates the kill switch. It only reads an environment variable
// and stats one marker path; it never opens, creates, or reads the message
// store. Any uncertainty about the marker fails closed.
func CheckSwitch() SwitchState {
	state := SwitchState{Enabled: true, Reason: "enabled"}
	if root, err := store.StateRoot(); err == nil {
		state.Marker = filepath.Join(root, MarkerFile)
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SwitchEnv))) {
	case "off", "0", "false", "no", "disabled":
		return SwitchState{Reason: "environment " + SwitchEnv + "=off", Marker: state.Marker}
	}
	if state.Marker != "" {
		if _, err := os.Lstat(state.Marker); err == nil {
			return SwitchState{Reason: "marker file " + state.Marker + " exists", Marker: state.Marker}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return SwitchState{Reason: "marker file " + state.Marker + " could not be checked, failing closed", Marker: state.Marker}
		}
	}
	return state
}

// AgentEnvironment reports whether launch markers of a dispatched agent are
// present. This is a guard rail against accidents, not a security boundary:
// any process can unset these variables.
func AgentEnvironment() (bool, string) {
	for _, name := range []string{"AKAGENT_TASK_ID", "AKAGENT_EXECUTION_ID"} {
		if os.Getenv(name) != "" {
			return true, name
		}
	}
	if strings.EqualFold(os.Getenv("AGENT_INBOX_MODE"), "unattended") {
		return true, "AGENT_INBOX_MODE=unattended"
	}
	return false, ""
}

var addressUnsafe = regexp.MustCompile(`[^A-Za-z0-9._+-]+`)

// hostname is a test seam.
var hostname = os.Hostname

// Address returns the reserved operator address for this machine:
// operator:<sanitized short hostname>.
func Address() string {
	name, err := hostname()
	if err != nil {
		name = ""
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	name = strings.Trim(strings.ToLower(addressUnsafe.ReplaceAllString(name, "-")), "-._+")
	if len(name) > 64 {
		name = name[:64]
	}
	if name == "" {
		name = "local"
	}
	return "operator:" + name
}
