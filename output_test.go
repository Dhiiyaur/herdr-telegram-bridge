package main

import "testing"

func TestPiReplyIgnoresRedrawnFooterAndPrompt(t *testing.T) {
	footer := "\n\n────────────────\n\n────────────────\n~/Desktop/B\n"
	before := "Pi startup\n[Extensions]\n  herdr-agent-state.ts" + footer + "old token counters"
	after := "Pi startup\n[Extensions]\n  herdr-agent-state.ts\n\n test\n\n Ready. What would you like to test?\n" + footer + "new token counters"
	if got := turnOutput("pi", "test", before, after); got != "Ready. What would you like to test?" {
		t.Fatalf("unexpected reply: %q", got)
	}
	if got := turnOutput("pi", "test", before, "unrelated terminal\nnew output"+footer); got != "" {
		t.Fatalf("unexpected output without overlap: %q", got)
	}
}

func TestPiCommandReplyWhenStitchedHistoryChanges(t *testing.T) {
	prompt := `can you "ls" in desktop/b`
	before := "yoo\n\n Yoo! What’s up?\n old preview"
	want := "$ ls\n\n telegram-bridge\n\n Took 0.1s\n\n ~/Desktop/B contains:\n ```text\n   telegram-bridge\n ```"
	after := "earlier stitched history\n yoo\n Yoo! What’s up?\n " + prompt + "\n\n " + want + "\n\n────────────────\n────────────────\n~/Desktop/B\nnew token counters"
	if got := turnOutput("pi", prompt, before, after); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, duplicate := range []string{before + "\n" + prompt, prompt + "\n" + before} {
		if got := turnOutput("pi", prompt, duplicate, after); got != "" {
			t.Fatalf("unexpected fallback for previously visible prompt: %q", got)
		}
	}
}
