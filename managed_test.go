package main

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestManagedPiCreatesReusesAndReplaces(t *testing.T) {
	ctx := context.Background()
	live, starts := false, 0
	h := hcClient{run: func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "ls":
			if live {
				return []byte(`{"terminals":[{"address":"t2","state":"live"}]}`), nil
			}
			return []byte(`{"terminals":[]}`), nil
		case "run":
			want := []string{"run", "--json", "--bg", "--no-parent", "--cwd", "/project", "--label", "herdr-telegram=42", "--", "/bin/pi"}
			if !slices.Equal(want, args) {
				t.Fatalf("unexpected run: %v", args)
			}
			live = true
			starts++
			return []byte(`{"address":"t2"}`), nil
		case "get":
			return terminalJSON("idle"), nil
		}
		t.Fatalf("unexpected command: %v", args)
		return nil, nil
	}}
	m := managedPi{hc: h, label: "herdr-telegram=42", workdir: "/project", bin: "/bin/pi"}
	if _, _, err := m.resolve(ctx, false); !errors.Is(err, errNoManagedAgent) {
		t.Fatalf("status: %v", err)
	}
	for i, want := range []bool{true, false, true} {
		if i == 2 {
			live = false
		}
		a, created, err := m.resolve(ctx, true)
		if err != nil || a.Pane != "t2" || created != want {
			t.Fatalf("step %d: %+v, %v, %v", i, a, created, err)
		}
	}
	if starts != 2 {
		t.Fatalf("started %d terminals", starts)
	}
}
