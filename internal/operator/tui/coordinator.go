package tui

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// CoordinatorRoute is a routing hint, not an operator identity or an
// authorization signal. An unavailable route never retains an old address.
type CoordinatorRoute struct {
	Status  string
	Address string
}

// ReadCoordinatorRoute delegates to the installed workflow resolver. It runs
// only when the operator opens help, never as part of a poll or draw.
func ReadCoordinatorRoute() CoordinatorRoute {
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-workflow", "--format", "json", "machine-coordinator", "read")
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return CoordinatorRoute{Status: "resolver not installed"}
	}
	if err != nil {
		return CoordinatorRoute{Status: "resolver unavailable"}
	}
	return decodeCoordinatorRoute(out)
}

func decodeCoordinatorRoute(out []byte) CoordinatorRoute {
	var result struct {
		Reason string
		Route  struct{ Address string }
	}
	if json.Unmarshal(out, &result) == nil {
		switch result.Reason {
		case "valid":
			if digest, ok := strings.CutPrefix(result.Route.Address, "workflow:v1:"); ok && len(digest) == 64 {
				if _, err := hex.DecodeString(digest); err == nil {
					return CoordinatorRoute{Status: "available", Address: result.Route.Address}
				}
			}
		case "no_alias":
			return CoordinatorRoute{Status: "not configured"}
		case "alias_destination_unavailable":
			return CoordinatorRoute{Status: "stale (destination unavailable)"}
		}
	}
	return CoordinatorRoute{Status: "route unavailable"}
}
