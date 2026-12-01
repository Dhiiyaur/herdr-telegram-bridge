package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type agent struct {
	Pane, Terminal, Status, App string
	Turn                        uint64
}

type agentClient interface {
	get(context.Context, string) (agent, error)
	read(context.Context, string) (string, error)
	prompt(context.Context, agent, string) (agent, error)
}

type bridge struct {
	owner     int64
	target    string
	herdr     agentClient
	send      func(context.Context, int64, string) error
	typing    func(context.Context, int64) error
	piSession string
	control   func(context.Context, agent, string, string) (string, error)
	resolve   func(context.Context, bool) (agent, bool, error)
}

func ready(status string) bool { return status == "idle" || status == "done" }

func newOutput(before, after string) string {
	lines := func(s string) []string {
		return strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n")
	}
	if strings.TrimSpace(before) == "" || before == after {
		return ""
	}
	a, b := lines(before), lines(after)
	for n := min(len(a), len(b)); n >= min(len(a), 2); n-- {
		if slices.Equal(a[len(a)-n:], b[:n]) {
			return strings.TrimSpace(strings.Join(b[n:], "\n"))
		}
	}
	return ""
}

// Pi redraws the input box and token counters on every turn. Those lines
// aren't conversation history and prevent a before/after overlap.
func piTranscript(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	rule := func(line string) bool {
		line = strings.TrimSpace(line)
		return strings.HasPrefix(line, "────────") && strings.Trim(line, "─") == ""
	}
	for i := len(lines) - 1; i >= 1; i-- {
		if !rule(lines[i]) {
			continue
		}
		footer := strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
		if !strings.HasPrefix(footer, "~/") && !strings.HasPrefix(footer, "/") {
			break
		}
		j := i - 1
		for j >= 0 && strings.TrimSpace(lines[j]) == "" {
			j--
		}
		if j >= 0 && rule(lines[j]) {
			lines = lines[:j]
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// Compare nonblank lines, but return the original text with its paragraph and
// code-block formatting intact. hc's stitched history can change where the
// snapshot starts, so use the prompt as a fallback only when it is unambiguous.
func turnOutput(app, prompt, before, after string) string {
	if app != "pi" {
		return newOutput(before, after)
	}
	index := func(screen string) (lines, keys []string, positions []int) {
		lines = strings.Split(piTranscript(screen), "\n")
		for i, line := range lines {
			if key := strings.TrimSpace(line); key != "" {
				keys = append(keys, key)
				positions = append(positions, i)
			}
		}
		return
	}
	_, old, _ := index(before)
	lines, keys, positions := index(after)
	for n := min(len(old), len(keys)); n >= max(1, min(len(old), 2)); n-- {
		if slices.Equal(old[len(old)-n:], keys[:n]) {
			if n < len(keys) && keys[n] == prompt {
				n++
			}
			if n == len(keys) {
				return ""
			}
			return strings.TrimSpace(strings.Join(lines[positions[n]:], "\n"))
		}
	}
	if prompt == "" || slices.Contains(old, prompt) {
		return ""
	}
	anchor := -1
	for i, key := range keys {
		if key != prompt {
			continue
		}
		if anchor >= 0 {
			return ""
		}
		anchor = positions[i]
	}
	if anchor < 0 {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[anchor+1:], "\n"))
}

func excerpt(text string) string {
	// Limit by bytes, an upper bound on Telegram's character count.
	if len(text) <= 3800 {
		return text
	}
	i := len(text) - 3800
	for !utf8.RuneStart(text[i]) {
		i++
	}
	return "[… earlier output omitted]\n" + text[i:]
}

func (b bridge) handle(ctx context.Context, u update) error {
	return b.handleAt(ctx, u, time.Now().Unix())
}

func (b bridge) handleAt(ctx context.Context, u update, now int64) error {
	m := u.Message
	if m == nil || m.From == nil || m.From.IsBot || m.From.ID != b.owner ||
		m.Chat.Type != "private" || m.Chat.ID != b.owner || m.Date <= 0 || m.Date < now-300 {
		return nil
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		return nil
	}
	stopTyping := func() {}
	defer func() { stopTyping() }()
	reply := func(s string) error {
		stopTyping()
		return b.send(ctx, m.Chat.ID, s)
	}
	if utf8.RuneCountInString(text) > 4000 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return reply("Send a single line of plain text (up to 4,000 characters).")
	}
	op, arg := "prompt", text
	if strings.HasPrefix(text, "/") {
		command, rest, _ := strings.Cut(text, " ")
		op, arg = command[1:], strings.TrimSpace(rest)
		switch op {
		case "start":
			if b.control == nil {
				return reply("Connected. Send a text prompt, or use /status or /show.")
			}
			return reply("Connected. Send a prompt or use /status, /show, /new, /reset, /resume, /model or /usage.")
		case "status", "show", "new", "reset", "usage":
			if arg != "" {
				return reply("Usage: /" + op)
			}
		case "resume", "model":
		default:
			return reply("Unknown command. Use /start to see what is available.")
		}
		if op != "status" && op != "show" && b.control == nil {
			return reply("This command requires the Pi extension. See README for setup.")
		}
	}

	if op == "prompt" && b.typing != nil {
		stopTyping = keepTyping(ctx, m.Chat.ID, 4*time.Second, b.typing)
	}

	var a agent
	var err error
	var created bool
	if b.resolve != nil {
		a, created, err = b.resolve(ctx, op != "status" && op != "show")
		if errors.Is(err, errNoManagedAgent) {
			return reply("No active session. Send a message to start one.")
		}
		if err != nil {
			return reply("Could not start or find the Pi session. Check Herdr Core on the host.")
		}
	} else {
		a, err = b.herdr.get(ctx, b.target)
	}
	if err != nil || a.Pane == "" || a.Terminal == "" {
		return reply("Could not read the configured Herdr agent. Check it on the host.")
	}
	if op == "show" {
		if !localTerminal.MatchString(a.Pane) {
			return reply("This session is not a local Herdr terminal.")
		}
		return reply("On your Mac with Herdr.app open, run:\n\nherdr-app do terminal.peek --terminal " + a.Pane + "\n\nClick Keep as Tab to leave it open. This shows the same live Telegram session.")
	}
	if op == "status" {
		if a.Status == "" {
			a.Status = "unknown"
		}
		return reply("Herdr agent status: " + a.Status)
	}
	if !ready(a.Status) {
		if a.Status == "blocked" {
			return reply("The agent needs attention. Check Herdr on the host; nothing was submitted.")
		}
		return reply("The agent is not ready. Nothing was submitted; try /status.")
	}

	if b.control != nil {
		answer, err := b.control(ctx, a, op, arg)
		if err != nil {
			return reply("Pi did not confirm the request. Check the extension and the Herdr pane before retrying.")
		}
		if created && op == "prompt" {
			answer = "Started a fresh Pi session.\n\n" + answer
		}
		return reply(excerpt(answer))
	}

	var before string
	var session *os.File
	var offset int64
	if b.piSession != "" {
		if a.App != "pi" {
			return reply("PI_SESSION_FILE requires a Pi terminal. Nothing was submitted.")
		}
		session, offset, err = openPiSession(b.piSession)
		if err != nil {
			return reply("Could not open the configured Pi session file. Nothing was submitted.")
		}
		defer session.Close()
	} else {
		before, err = b.herdr.read(ctx, a.Pane)
		if err != nil {
			return reply("Could not read the agent's terminal. Nothing was submitted.")
		}
	}
	current, err := b.herdr.get(ctx, a.Pane)
	if err != nil || current.Terminal != a.Terminal || current.Turn != a.Turn || !ready(current.Status) {
		return reply("The agent changed, became busy, or is unreachable. Nothing was submitted.")
	}
	settled, err := b.herdr.prompt(ctx, current, text)
	if err != nil {
		return reply("Could not confirm completion. The prompt may have been submitted; check Herdr before retrying.")
	}
	if settled.Terminal != a.Terminal {
		return reply("The agent changed. Check Herdr on the host.")
	}
	if settled.Status == "blocked" {
		return reply("The agent needs attention. Check Herdr on the host; the bridge will not approve anything.")
	}
	if !ready(settled.Status) {
		return reply("The agent did not report completion. Check Herdr on the host.")
	}
	if session != nil {
		answer, err := piReply(session, offset, text)
		if err != nil {
			return reply("Pi finished, but no matching reply was found in the configured session file. Check PI_SESSION_FILE before retrying.")
		}
		final, err := b.herdr.get(ctx, a.Pane)
		if err != nil || final.Terminal != a.Terminal || final.Turn != settled.Turn || !ready(final.Status) {
			return reply("The terminal changed before its reply could be verified.")
		}
		return reply(excerpt(answer))
	}
	after, err := b.herdr.read(ctx, a.Pane)
	if err != nil {
		return reply("The agent settled, but its terminal output could not be read.")
	}
	final, err := b.herdr.get(ctx, a.Pane)
	if err != nil || final.Terminal != a.Terminal || final.Turn != settled.Turn || !ready(final.Status) {
		return reply("The terminal changed before its output could be verified.")
	}
	delta := turnOutput(a.App, text, before, after)
	if delta == "" {
		return reply("The agent settled, but I could not isolate new terminal output. Check Herdr on the host.")
	}
	return reply("Herdr terminal excerpt (may include UI):\n\n" + excerpt(delta))
}
