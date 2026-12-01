package main

import (
	"context"
	"errors"
	"time"
)

var errNoManagedAgent = errors.New("no managed Pi session is running")

type managedPi struct {
	hc      hcClient
	label   string
	workdir string
	bin     string
}

// Herdr Core keeps the label on the terminal, so a bridge restart can find
// the same session without saving an address or taking over unrelated panes.
func (m managedPi) resolve(ctx context.Context, start bool) (agent, bool, error) {
	var list struct {
		Terminals []struct{ Address, State string }
	}
	if err := m.hc.call(ctx, &list, 5*time.Second, "ls", "--json", "--label", m.label); err != nil {
		return agent{}, false, err
	}
	address := ""
	for _, t := range list.Terminals {
		if !localTerminal.MatchString(t.Address) || t.State != "live" {
			continue
		}
		if address != "" {
			return agent{}, false, errors.New("multiple live terminals have the bridge label")
		}
		address = t.Address
	}
	created := false
	if address == "" {
		if !start {
			return agent{}, false, errNoManagedAgent
		}
		var result struct{ Address string }
		if err := m.hc.call(ctx, &result, 12*time.Second, "run", "--json", "--bg", "--no-parent", "--cwd", m.workdir, "--label", m.label, "--", m.bin); err != nil {
			return agent{}, false, err
		}
		if !localTerminal.MatchString(result.Address) {
			return agent{}, false, errors.New("invalid address from hc run")
		}
		address, created = result.Address, true
	}
	if !start {
		a, err := m.hc.get(ctx, address)
		if err == nil && a.App != "pi" {
			err = errors.New("managed terminal is not running Pi")
		}
		return a, false, err
	}
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	retry := time.NewTicker(300 * time.Millisecond)
	defer retry.Stop()
	for {
		a, err := m.hc.get(wait, address)
		if err == nil && a.App == "pi" && a.Status != "" {
			return a, created, nil
		}
		select {
		case <-wait.Done():
			return agent{}, false, errors.New("managed Pi terminal did not report its status")
		case <-retry.C:
		}
	}
}
