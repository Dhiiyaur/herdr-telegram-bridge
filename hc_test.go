package main

import (
	"context"
	"testing"
)

func TestHCDoesNotInheritSenderPane(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t20")
	t.Setenv("HC_TERMINAL_SOCKET", "/tmp/example.sock")
	got, err := newHC("sh").run(context.Background(), "-c", `printf '%s|%s' "${HC_TERMINAL_ID-unset}" "$HC_TERMINAL_SOCKET"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "unset|/tmp/example.sock" {
		t.Fatalf("unexpected hc environment: %q", got)
	}
}
