package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

type config struct {
	token, target, hcBin, state, piSession, workdir, piBin string
	owner                                                  int64
	piCommands                                             bool
}

var tokenPattern = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)

func loadConfig(path string) (config, error) {
	values := map[string]string{}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return config{}, fmt.Errorf("open config: %w", err)
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for n := 1; sc.Scan(); n++ {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, val, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" {
				return config{}, fmt.Errorf("invalid config assignment on line %d", n)
			}
			val = strings.TrimSpace(val)
			if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
				val = val[1 : len(val)-1]
			}
			values[strings.TrimSpace(key)] = val
		}
		if err := sc.Err(); err != nil {
			return config{}, err
		}
	}
	get := func(key string) string {
		if s, ok := os.LookupEnv(key); ok {
			return strings.TrimSpace(s)
		}
		return values[key]
	}
	c := config{token: get("TELEGRAM_BOT_TOKEN"), target: get("HC_TERMINAL"),
		hcBin: get("HC_BIN"), state: get("BRIDGE_STATE_DIR"), piSession: get("PI_SESSION_FILE"), piCommands: get("PI_COMMANDS") == "1"}
	c.workdir, c.piBin = get("PI_WORKDIR"), get("PI_BIN")
	if !tokenPattern.MatchString(c.token) {
		return config{}, errors.New("TELEGRAM_BOT_TOKEN must be a valid BotFather token")
	}
	owner, err := strconv.ParseInt(get("TELEGRAM_ALLOWED_USER_ID"), 10, 64)
	if err != nil || owner <= 0 {
		return config{}, errors.New("TELEGRAM_ALLOWED_USER_ID must be your positive numeric Telegram user ID, not part of the bot token")
	}
	c.owner = owner
	if c.workdir == "" && c.target == "" {
		return config{}, errors.New("set PI_WORKDIR or HC_TERMINAL (see .env.example)")
	}
	if c.workdir != "" {
		info, err := os.Stat(c.workdir)
		if !filepath.IsAbs(c.workdir) || err != nil || !info.IsDir() {
			return config{}, errors.New("PI_WORKDIR must be an existing absolute directory")
		}
		c.piCommands = true
		if c.piBin == "" {
			c.piBin = "pi"
		}
	}
	if c.hcBin == "" {
		c.hcBin = "hc"
	}
	if c.state == "" {
		c.state = ".bridge-state"
	}
	return c, nil
}

type checkpoint struct{ base string }

func openCheckpoint(dir, botID string) (checkpoint, func(), error) {
	s := checkpoint{filepath.Join(dir, "bot-"+botID)}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return s, nil, err
	}
	path := s.base + ".lock"
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return s, nil, errors.New("this bot already has a bridge lock; see README for recovery")
	}
	if err != nil {
		return s, nil, err
	}
	release := func() { _ = f.Close(); _ = os.Remove(path) }
	if _, err := fmt.Fprintln(f, os.Getpid()); err != nil {
		release()
		return s, nil, err
	}
	return s, release, nil
}

func (s checkpoint) load() (int64, error) {
	b, err := os.ReadFile(s.base + ".offset")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("invalid saved Telegram offset")
	}
	return n, nil
}

func (s checkpoint) save(n int64) error {
	tmp, err := os.CreateTemp(filepath.Dir(s.base), ".offset-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintln(tmp, n)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), s.base+".offset")
}

func run(ctx context.Context, c config) error {
	bot, _, _ := strings.Cut(c.token, ":")
	s, release, err := openCheckpoint(c.state, bot)
	if err != nil {
		return err
	}
	defer release()
	h := newHC(c.hcBin)
	t := newTelegram(c.token)
	b := bridge{owner: c.owner, herdr: h, send: t.send, typing: t.typing, piSession: c.piSession}
	if c.workdir != "" {
		b.resolve = (managedPi{hc: h, label: "herdr-telegram=" + bot, workdir: c.workdir, bin: c.piBin}).resolve
	} else {
		a, err := h.get(ctx, c.target)
		if err != nil || a.Terminal == "" {
			return errors.New("cannot use HC_TERMINAL: run hc ls and select a live coding agent that reports status")
		}
		if c.piCommands && a.App != "pi" {
			return errors.New("PI_COMMANDS requires a Pi terminal")
		}
		b.target = a.Pane
	}
	if c.piCommands {
		b.control = (piControl{hc: h}).request
	}
	if err := t.setCommands(ctx, c.piCommands); err != nil && ctx.Err() == nil {
		log.Print("Could not update Telegram's command menu; commands still work when typed.")
	}
	log.Print("Go bridge polling Telegram. Press Ctrl+C to stop.")
	return poll(ctx, t.updates, s, b.handle, log.Print)
}

func main() {
	log.SetFlags(0)
	path := flag.String("config", ".env", "config file (empty to use only environment variables)")
	flag.Parse()
	c, err := loadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
