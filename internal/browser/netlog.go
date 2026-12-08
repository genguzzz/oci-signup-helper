package browser

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// The debug network log (SELFHOST_DEBUG_NETLOG=true) writes every request of a session — URL,
// method, resource type, frame, status and request body — to <data>/debug/netlog/<task>-<run>.jsonl,
// for studying what the site and its embedded services collect. It is off by default. The
// password, card number, CVV and verification-link tokens are replaced before anything is
// written, and any other card-like number (13-19 digits passing Luhn) is masked too.

const netLogBodyLimit = 64 << 10

var longDigitsRE = regexp.MustCompile(`\d[\d -]{10,}\d`)

func debugNetLogEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SELFHOST_DEBUG_NETLOG"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// netLogSecrets are the values never written to the network log.
func (s *Session) netLogSecrets() []string {
	out := []string{s.prof("password"), cardStr(s.card, "number"), cardStr(s.card, "cvv")}
	s.mu.Lock()
	link := s.verificationLink
	s.mu.Unlock()
	if u, err := url.Parse(link); err == nil {
		for _, vs := range u.Query() {
			for _, v := range vs {
				if len(v) >= 8 {
					out = append(out, v, url.QueryEscape(v))
				}
			}
		}
	}
	keep := out[:0]
	for _, v := range out {
		if len(v) >= 3 {
			keep = append(keep, v)
		}
	}
	return keep
}

func (s *Session) netLogStage() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.currentStage
}

func maskNetLog(text string, secrets []string) string {
	for _, v := range secrets {
		text = strings.ReplaceAll(text, v, "[secret]")
	}
	// Backstop for card numbers in other formats: 13-19 digits with a card-network first digit
	// (2-6) that pass the Luhn check. Epoch-millisecond timestamps start with 1 and stay readable.
	return longDigitsRE.ReplaceAllStringFunc(text, func(m string) string {
		d := strings.NewReplacer(" ", "", "-", "").Replace(m)
		if len(d) >= 13 && len(d) <= 19 && d[0] >= '2' && d[0] <= '6' && luhnValid(d) {
			return "[card]"
		}
		return m
	})
}

func luhnValid(d string) bool {
	sum, double := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if double {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

// startNetLog attaches the debug network log to page when it is enabled; the returned func closes it.
func (s *Session) startNetLog(page dom.Page) func() {
	src, ok := page.(dom.NetLogSource)
	if !ok || !debugNetLogEnabled() || s.dataDir == "" {
		return func() {}
	}
	dir := filepath.Join(s.dataDir, "debug", "netlog")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		browserLog.Warn("debug network log disabled: " + err.Error())
		return func() {}
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s.jsonl", s.TaskID, s.RunID))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		browserLog.Warn("debug network log disabled: " + err.Error())
		return func() {}
	}
	s.emit("warn", "Debug network log is on: "+filepath.Base(path))
	var mu sync.Mutex
	closed := false
	enc := json.NewEncoder(f)
	src.OnNetEntry(func(e dom.NetEntry) {
		secrets := s.netLogSecrets()
		body := e.PostData
		if len(body) > netLogBodyLimit {
			body = body[:netLogBodyLimit] + fmt.Sprintf("…[%d bytes]", len(e.PostData))
		}
		rec := map[string]any{
			"t": time.Now().UTC().Format("15:04:05.000"), "stage": s.netLogStage(),
			"method": e.Method, "type": e.ResourceType, "status": e.Status,
			"url": maskNetLog(e.URL, secrets), "frame": maskNetLog(e.FrameURL, secrets),
		}
		if body != "" {
			rec["body"] = maskNetLog(body, secrets)
		}
		if e.Failure != "" {
			rec["failure"] = e.Failure
		}
		mu.Lock()
		defer mu.Unlock()
		if !closed {
			_ = enc.Encode(rec)
		}
	})
	return func() {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		_ = f.Close()
	}
}
