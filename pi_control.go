package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type piControl struct{ hc hcClient }

func (p piControl) request(ctx context.Context, expected agent, op, arg string) (string, error) {
	a, err := p.hc.get(ctx, expected.Pane)
	if err != nil || a.App != "pi" || a.Terminal != expected.Terminal || a.Turn != expected.Turn || !ready(a.Status) {
		return "", errors.New("Pi pane is not ready")
	}
	dir, err := os.MkdirTemp("", "herdr-tg-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	body, err := json.Marshal(map[string]string{"op": op, "arg": arg})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "request.json"), body, 0600); err != nil {
		return "", err
	}
	args := []string{"send", "--json"}
	if a.Status == "idle" {
		args = append(args, "--if", "idle")
	}
	args = append(args, "--", a.Pane, "/telegram-bridge "+base64.RawURLEncoding.EncodeToString([]byte(dir)))
	var ack json.RawMessage
	if err := p.hc.call(ctx, &ack, 12*time.Second, args...); err != nil {
		return "", err
	}
	timeout := 15 * time.Second
	if op == "prompt" {
		timeout = 120 * time.Second
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	// Lightweight completion wait; periodically check for local approval prompts.
	check := time.NewTicker(2 * time.Second)
	defer check.Stop()
	for {
		bytes, err := os.ReadFile(filepath.Join(dir, "response.json"))
		if err == nil {
			var res struct{ Text string }
			if json.Unmarshal(bytes, &res) != nil || res.Text == "" {
				return "", errors.New("invalid Pi response")
			}
			return res.Text, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		select {
		case <-wait.Done():
			return "", wait.Err()
		case <-ticker.C:
		case <-check.C:
			if op == "prompt" {
				if state, err := p.hc.get(wait, a.Pane); err == nil && state.Terminal == a.Terminal && state.Status == "blocked" {
					return "Pi needs attention in Herdr. The bridge will not approve anything.", nil
				}
			}
		}
	}
}
