package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

var localTerminal = regexp.MustCompile(`^t[0-9a-z]+$`)

type hcClient struct {
	run func(context.Context, ...string) ([]byte, error)
}

func newHC(bin string) hcClient {
	return hcClient{run: func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		// A sender pane makes hc wrap messages in <hc> tags. Pi then sees
		// /telegram-bridge as prompt text instead of a slash command.
		cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
			return strings.HasPrefix(entry, "HC_TERMINAL_ID=")
		})
		return cmd.Output()
	}}
}

func (h hcClient) call(ctx context.Context, result any, timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := h.run(ctx, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, result)
}

func (h hcClient) get(ctx context.Context, target string) (agent, error) {
	if target == "" || strings.ContainsAny(target, `/\`) {
		return agent{}, errors.New("target must be a local terminal")
	}
	var out struct {
		Address, State string
		Created        uint64 `json:"created_ms"`
		Turn           uint64
		Reported       bool
		Foreground     struct{ PID int }
		Status         struct{ App, State string }
	}
	if err := h.call(ctx, &out, 5*time.Second, "get", "--json", "--", target); err != nil {
		return agent{}, err
	}
	if !localTerminal.MatchString(out.Address) || out.State != "live" || !out.Reported ||
		out.Foreground.PID <= 0 || out.Status.App == "" || out.Created == 0 {
		return agent{}, errors.New("terminal is not a live status-reporting agent")
	}
	return agent{Pane: out.Address, Terminal: fmt.Sprintf("%d:%d:%s", out.Created, out.Foreground.PID, out.Status.App), Status: out.Status.State, App: out.Status.App, Turn: out.Turn}, nil
}

func (h hcClient) read(ctx context.Context, target string) (string, error) {
	var out struct{ Text *string }
	err := h.call(ctx, &out, 12*time.Second, "read", "--json", "--lines", "60", "--", target)
	if err != nil {
		return "", err
	}
	if out.Text == nil {
		return "", errors.New("missing terminal snapshot")
	}
	return *out.Text, nil
}

func (h hcClient) prompt(ctx context.Context, expected agent, text string) (agent, error) {
	a, err := h.get(ctx, expected.Pane)
	if err != nil || a.Terminal != expected.Terminal || a.Turn != expected.Turn || !ready(a.Status) {
		return agent{}, errors.New("terminal is not ready")
	}
	const wait = 120 * time.Second
	args := []string{"send", "--json", "--wait", "--timeout", "120"}
	// hc accepts an exact idle/working guard, but not done. For done, use
	// the fresh status check above and leave hc's blocked protection on.
	if a.Status == "idle" {
		args = append(args, "--if", "idle")
	}
	args = append(args, "--", a.Pane, text)
	var out struct {
		Wait *struct {
			Terminal, Reason, Status string
			Ended                    bool
			Turn                     *uint64
		}
	}
	if err := h.call(ctx, &out, wait+10*time.Second, args...); err != nil {
		return agent{}, err
	}
	if out.Wait == nil || !out.Wait.Ended || out.Wait.Reason != "status" ||
		out.Wait.Terminal != a.Pane {
		return agent{}, errors.New("hc did not confirm the turn settled")
	}
	after, err := h.get(ctx, a.Pane)
	if err != nil || after.Terminal != a.Terminal || (out.Wait.Turn != nil && after.Turn != *out.Wait.Turn) {
		return agent{}, errors.New("terminal occupant changed")
	}
	if out.Wait.Status == "blocked" || after.Status == "blocked" {
		after.Status = "blocked"
	} else if !ready(out.Wait.Status) || !ready(after.Status) {
		after.Status = "unknown"
	}
	return after, nil
}
