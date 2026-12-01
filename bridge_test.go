package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sampleUpdate(id, user int64, text string, now int64) update {
	var u update
	payload := fmt.Sprintf(`{"update_id":%d,"message":{"date":%d,"from":{"id":%d,"is_bot":false},"chat":{"id":%d,"type":"private"},"text":%q}}`, id, now, user, user, text)
	if err := json.Unmarshal([]byte(payload), &u); err != nil {
		panic(err)
	}
	return u
}

func terminalJSON(state string) []byte {
	return []byte(fmt.Sprintf(`{"address":"t2","state":"live","created_ms":23,"reported":true,"foreground":{"pid":56},"status":{"app":"pi","state":%q}}`, state))
}

func TestRoundTripAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().Unix()
	d := t.TempDir()
	s, release, err := openCheckpoint(d, "123")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, done, err := openCheckpoint(d, "123"); err == nil {
		done()
		t.Fatal("second process took the same lock")
	}
	var calls []string
	typingSeen := make(chan struct{}, 1)
	reads := 0
	h := hcClient{run: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "get":
			return terminalJSON("idle"), nil
		case "read":
			reads++
			if reads == 1 {
				return []byte(`{"text":"old line\nold prompt"}`), nil
			}
			return []byte(`{"text":"old line\nold prompt\nnew answer"}`), nil
		case "send":
			select {
			case <-typingSeen:
			case <-ctx.Done():
				return nil, fmt.Errorf("did not receive typing indicator: %w", ctx.Err())
			}
			want := []string{"send", "--json", "--wait", "--timeout", "120", "--if", "idle", "--", "t2", "-Review this"}
			if !reflect.DeepEqual(args, want) {
				t.Errorf("send args = %v; want %v", args, want)
			}
			if offset, err := s.load(); err != nil || offset != 102 {
				t.Errorf("checkpoint at send: %d, %v", offset, err)
			}
			return []byte(`{"wait":{"terminal":"t2","reason":"status","status":"done","ended":true}}`), nil
		default:
			return nil, fmt.Errorf("unexpected command %s", args[0])
		}
	}}

	sent := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123:test/getUpdates":
			list := []update{sampleUpdate(100, 7, "unauthorized", now), sampleUpdate(101, 42, "-Review this", now)}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": list})
		case "/bot123:test/sendChatAction":
			var params struct {
				Chat   int64 `json:"chat_id"`
				Action string
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil || params.Chat != 42 || params.Action != "typing" {
				t.Errorf("unexpected chat action: %+v, %v", params, err)
			}
			select {
			case typingSeen <- struct{}{}:
			default:
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
		case "/bot123:test/sendMessage":
			var params struct {
				Text string
				Chat int64 `json:"chat_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				t.Error(err)
				return
			}
			if params.Chat != 42 {
				t.Errorf("unexpected chat %d", params.Chat)
			}
			sent <- params.Text
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	tg := telegram{srv.URL + "/bot123:test", srv.Client()}
	b := bridge{owner: 42, target: "reviewer", herdr: h, send: tg.send, typing: tg.typing}
	for i := 0; i < 2; i++ {
		loopCtx, stop := context.WithCancel(ctx)
		fetched := false
		get := func(ctx context.Context, offset int64) ([]update, error) {
			if fetched {
				stop()
				return nil, nil
			}
			fetched = true
			if want := []int64{0, 102}[i]; offset != want {
				t.Errorf("offset %d; want %d", offset, want)
			}
			return tg.updates(ctx, offset)
		}
		err := poll(loopCtx, get, s, b.handle, t.Log)
		stop()
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("expected one reply, got %d", len(sent))
	}
	if reply := <-sent; !strings.HasSuffix(reply, "\n\nnew answer") || strings.Contains(reply, "old prompt") {
		t.Fatalf("unexpected reply: %q", reply)
	}
	want := []string{"get", "read", "get", "get", "send", "get", "read", "get"}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %v; want %v", calls, want)
	}
}

func TestTypingRefreshesAndCancelsInFlightRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	calls := 0
	stop := keepTyping(ctx, 42, 5*time.Millisecond, func(ctx context.Context, _ int64) error {
		calls++
		started <- struct{}{}
		if calls == 2 {
			<-ctx.Done()
		}
		return fmt.Errorf("typing is best effort")
	})
	defer stop()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("typing indicator did not refresh")
		}
	}
	stop()
	if calls != 2 {
		t.Fatalf("expected two typing calls, got %d", calls)
	}
}

func TestHCSendSettledAndBlocked(t *testing.T) {
	for _, tc := range []struct {
		state, reason, want string
		sends               int
	}{
		{"done", "status", "done", 1},
		{"blocked", "status", "", 0},
		{"done", "timeout", "", 1},
	} {
		t.Run(tc.state+"/"+tc.reason, func(t *testing.T) {
			sends := 0
			h := hcClient{run: func(_ context.Context, args ...string) ([]byte, error) {
				if args[0] == "get" {
					return terminalJSON(tc.state), nil
				}
				sends++
				for _, arg := range args {
					if arg == "--force" || arg == "--if" {
						t.Fatalf("unexpected flag %s", arg)
					}
				}
				return []byte(fmt.Sprintf(`{"wait":{"terminal":"t2","status":"done","reason":%q,"ended":true}}`, tc.reason)), nil
			}}
			got, err := h.prompt(context.Background(), agent{Pane: "t2", Terminal: "23:56:pi"}, "hi")
			if (err != nil) != (tc.want == "") || got.Status != tc.want || sends != tc.sends {
				t.Fatalf("got %+v, %v, sends=%d", got, err, sends)
			}
		})
	}
}
