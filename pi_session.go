package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// Keep a descriptor and byte offset from before submission. Never search
// existing history for a prompt: identical DMs may be sent repeatedly.
func openPiSession(path string) (*os.File, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		var end [1]byte
		if _, err := f.ReadAt(end[:], info.Size()-1); err == nil && end[0] == '\n' {
			return f, info.Size(), nil
		}
	}
	f.Close()
	return nil, 0, errors.New("Pi session is not a complete JSONL file")
}

func piReply(f *os.File, offset int64, prompt string) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size() - offset
	if size <= 0 || size > 8<<20 {
		return "", errors.New("invalid appended Pi session size")
	}
	var end [1]byte
	if _, err := f.ReadAt(end[:], info.Size()-1); err != nil || end[0] != '\n' {
		return "", errors.New("incomplete Pi session append")
	}
	sc := bufio.NewScanner(io.NewSectionReader(f, offset, size))
	sc.Buffer(make([]byte, 4096), 8<<20)
	return readPiReply(sc, prompt)
}

func readPiReply(sc *bufio.Scanner, prompt string) (string, error) {
	matched := false
	final := ""
	for sc.Scan() {
		var e struct {
			Type    string
			Message struct {
				Role, StopReason string
				Content          json.RawMessage
			}
		}
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return "", err
		}
		if e.Type != "message" || (e.Message.Role != "user" && e.Message.Role != "assistant") {
			continue
		}
		var blocks []struct{ Type, Text string }
		var texts []string
		if err := json.Unmarshal(e.Message.Content, &blocks); err == nil {
			for _, b := range blocks {
				if b.Type == "text" {
					texts = append(texts, b.Text)
				}
			}
		} else {
			var text string
			if err := json.Unmarshal(e.Message.Content, &text); err != nil {
				return "", err
			}
			texts = append(texts, text)
		}
		text := strings.TrimSpace(strings.Join(texts, "\n\n"))
		if e.Message.Role == "user" {
			if matched || text != prompt {
				return "", errors.New("ambiguous Pi session turn")
			}
			matched = true
		} else if matched {
			final = ""
			if e.Message.StopReason == "stop" {
				final = text
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if !matched || final == "" {
		return "", errors.New("no matching completed Pi reply")
	}
	return final, nil
}
