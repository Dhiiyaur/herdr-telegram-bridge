package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"
)

type update struct {
	ID      *int64 `json:"update_id"`
	Message *struct {
		From *struct {
			ID    int64
			IsBot bool `json:"is_bot"`
		}
		Chat struct {
			ID   int64
			Type string
		}
		Date int64
		Text string
	}
}

type telegramError struct{ code, retryAfter int }

func (e *telegramError) Error() string { return fmt.Sprintf("Telegram error (%d)", e.code) }

type telegram struct {
	base string
	http *http.Client
}

func newTelegram(token string) telegram {
	return telegram{"https://api.telegram.org/bot" + token, &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (t telegram) call(ctx context.Context, method string, params any, timeout time.Duration, result any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b, err := json.Marshal(params)
	if err != nil {
		return errors.New("cannot encode Telegram request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"/"+method, bytes.NewReader(b))
	if err != nil {
		return errors.New("cannot create Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return errors.New("Telegram network error")
	} // Never log an error containing the token URL.
	defer resp.Body.Close()
	var body struct {
		OK         bool
		Result     json.RawMessage
		ErrorCode  int `json:"error_code"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		if resp.StatusCode >= 400 {
			return &telegramError{code: resp.StatusCode}
		}
		return errors.New("invalid Telegram response")
	}
	if !body.OK || resp.StatusCode != http.StatusOK {
		if body.ErrorCode == 0 {
			body.ErrorCode = resp.StatusCode
		}
		return &telegramError{code: body.ErrorCode, retryAfter: body.Parameters.RetryAfter}
	}
	if result != nil {
		if err := json.Unmarshal(body.Result, result); err != nil {
			return errors.New("invalid Telegram result")
		}
	}
	return nil
}

func (t telegram) updates(ctx context.Context, offset int64) ([]update, error) {
	var list []update
	err := t.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": 25, "allowed_updates": []string{"message"},
	}, 35*time.Second, &list)
	if err == nil && list == nil {
		return nil, errors.New("invalid Telegram update list")
	}
	return list, err
}

func (t telegram) send(ctx context.Context, chat int64, text string) error {
	return t.call(ctx, "sendMessage", map[string]any{
		"chat_id": chat, "text": text, "link_preview_options": map[string]bool{"is_disabled": true},
	}, 12*time.Second, nil)
}

func (t telegram) typing(ctx context.Context, chat int64) error {
	return t.call(ctx, "sendChatAction", map[string]any{
		"chat_id": chat, "action": "typing",
	}, 3*time.Second, nil)
}

// Telegram clears the indicator after about five seconds or when a reply arrives.
func keepTyping(ctx context.Context, chat int64, interval time.Duration, typing func(context.Context, int64) error) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			// A typing indicator is best effort; never fail a prompt over it.
			_ = typing(ctx, chat)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (t telegram) setCommands(ctx context.Context, enabled bool) error {
	commands := []map[string]string{
		{"command": "start", "description": "Show bridge help"},
		{"command": "status", "description": "Check the Herdr agent"},
		{"command": "show", "description": "Get instructions to open this session in Herdr.app"},
	}
	if enabled {
		commands = append(commands,
			map[string]string{"command": "new", "description": "Start a fresh Pi session"},
			map[string]string{"command": "reset", "description": "Start fresh without deleting history"},
			map[string]string{"command": "resume", "description": "List saved Pi sessions to resume"},
			map[string]string{"command": "model", "description": "Show or change the Pi model"},
			map[string]string{"command": "usage", "description": "Show Pi session usage"},
		)
	}
	return t.call(ctx, "setMyCommands", map[string]any{
		"commands": commands, "scope": map[string]string{"type": "all_private_chats"},
	}, 12*time.Second, nil)
}

type offsetStore interface {
	load() (int64, error)
	save(int64) error
}

func poll(ctx context.Context, get func(context.Context, int64) ([]update, error), state offsetStore,
	handle func(context.Context, update) error, log func(...any)) error {
	offset, err := state.load()
	if err != nil {
		return err
	}
	delay := time.Second
	for ctx.Err() == nil {
		list, err := get(ctx, offset)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			delay = min(2*delay, 30*time.Second)
			wait := delay
			var e *telegramError
			if errors.As(err, &e) {
				switch e.code {
				case 401, 404:
					return errors.New("Telegram rejected the bot token")
				case 409:
					return errors.New("Telegram conflict: stop the other poller or remove the webhook; use a dedicated bot")
				}
				if e.retryAfter > 0 {
					wait = max(wait, time.Duration(min(e.retryAfter, 86400))*time.Second)
				}
			}
			log("Telegram polling failed; retrying in ", wait)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		delay = time.Second
		for _, u := range list {
			if ctx.Err() != nil {
				return nil
			}
			if u.ID == nil || *u.ID < offset || *u.ID == math.MaxInt64 {
				continue
			}
			// Record before dispatch: an interrupted turn may be lost, but a restart won't replay it.
			offset = *u.ID + 1
			if err := state.save(offset); err != nil {
				return fmt.Errorf("save Telegram offset: %w", err)
			}
			if err := handle(ctx, u); err != nil && ctx.Err() == nil {
				log("Could not deliver a reply; prompt will not be replayed.")
			}
		}
	}
	return nil
}
