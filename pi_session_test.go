package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPiSessionReplyAfterRepeatedPrompt(t *testing.T) {
	const prompt = "can you list desktop/b"
	const user = `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"can you list desktop/b"}]}}` + "\n"
	const old = `{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"old reply"}]}}` + "\n"
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(user+old), 0600); err != nil {
		t.Fatal(err)
	}
	f, offset, err := openPiSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := piReply(f, offset, prompt); err == nil {
		t.Fatal("previous turn was returned")
	}
	appendLines := func(lines string) {
		t.Helper()
		w, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if _, err := w.WriteString(lines); err != nil {
			t.Fatal(err)
		}
	}
	appendLines(user +
		`{"type":"message","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"I will check"}]}}` + "\n" +
		`{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"raw terminal output"}]}}` + "\n" +
		`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"internal"},{"type":"text","text":"Desktop/B contains telegram-bridge."}]}}` + "\n")
	if got, err := piReply(f, offset, prompt); err != nil || got != "Desktop/B contains telegram-bridge." {
		t.Fatalf("got %q, %v", got, err)
	}
	appendLines(user + old)
	if _, err := piReply(f, offset, prompt); err == nil {
		t.Fatal("multiple appended turns were accepted")
	}
}
