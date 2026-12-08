package browser

// Port of backend/mail_locator.py: queries mailhub for the verification message and its link.
// Connects to a localhost mailhub by default, or to a private / Docker service host when
// allowNonLocal is set. Requests never go through a proxy.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

// MailLocator implements browserapi.MailLocator against mailhub.
type MailLocator struct {
	BaseURL string
	Token   string
	Timeout time.Duration
}

var _ browserapi.MailLocator = (*MailLocator)(nil)

// NewMailLocator validates baseURL (localhost only unless allowNonLocal and a private host).
func NewMailLocator(baseURL, token string, timeout time.Duration, allowNonLocal bool) (*MailLocator, error) {
	u, err := url.Parse(baseURL)
	host := ""
	if err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if !captcha.LocalHosts[host] {
		if !(allowNonLocal && captcha.IsLocalOrPrivateHost(host)) {
			return nil, errors.New("MailLocator only allows localhost mailhub URLs")
		}
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &MailLocator{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, Timeout: timeout}, nil
}

// mailTransport is shared by all requests (direct: mailhub is local), so connections are pooled.
var mailTransport = &http.Transport{Proxy: nil, IdleConnTimeout: 90 * time.Second}

func (m *MailLocator) client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: mailTransport, Timeout: timeout}
}

func (m *MailLocator) get(u string, timeout time.Duration, limit int64) (int, []byte, error) {
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return 0, nil, errors.New("mailhub URL must use http:// or https://")
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.Token)
	req.Header.Set("Accept", "application/json")
	resp, err := m.client(timeout).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("mailhub unreachable: %s", urlReasonOf(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	return resp.StatusCode, body, nil
}

func urlReasonOf(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

// LocateVerificationMail checks whether a recent verification message is in mailhub.
func (m *MailLocator) LocateVerificationMail(mailbox string, sinceSeconds int) (map[string]any, error) {
	if sinceSeconds == 0 {
		sinceSeconds = 3600
	}
	q := url.Values{}
	q.Set("to", mailbox)
	q.Set("from", config.SiteMailFrom())
	q.Set("since", strconv.Itoa(max(60, min(sinceSeconds, 86400))))
	q.Set("limit", "3")
	status, body, err := m.get(m.BaseURL+"/api/messages?"+q.Encode(), m.Timeout, 128*1024)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("mailhub returned HTTP %d", status)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	rawItems, _ := payload["data"].([]any)
	matches := []map[string]string{}
	for i, it := range rawItems {
		if i >= 3 {
			break
		}
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		s := func(k, def string) string {
			if v, ok := item[k].(string); ok && v != "" {
				return v
			}
			if v, ok := item[k]; ok && v != nil && v != "" && v != false {
				return fmt.Sprint(v)
			}
			return def
		}
		matches = append(matches, map[string]string{
			"from":        s("from", ""),
			"from_name":   s("fromName", ""),
			"subject":     s("subject", "(no subject)"),
			"received_at": s("receivedAt", ""),
		})
	}
	found := len(matches) > 0
	notice := "No recent verification email found in mailhub yet."
	if found {
		notice = fmt.Sprintf("Verification email arrived: '%s' (%s)", matches[0]["subject"], matches[0]["received_at"])
	}
	return map[string]any{
		"checked_at": jsonval.NowISO(),
		"found":      found,
		"mailbox":    mailbox,
		"matches":    matches,
		"notice":     notice,
	}, nil
}

// WaitForVerificationLink long-polls mailhub for the verification email and returns its link.
// since is an epoch-ms timestamp (captured before clicking Verify) or a lookback in seconds.
func (m *MailLocator) WaitForVerificationLink(mailbox, since string, timeoutSeconds int) (string, error) {
	if m == nil {
		return "", errors.New("mailhub is not configured")
	}
	if timeoutSeconds == 0 {
		timeoutSeconds = 240
	}
	sinceVal := strings.TrimSpace(since)
	if sinceVal == "" {
		sinceVal = strconv.Itoa(max(300, timeoutSeconds*4))
	}
	q := url.Values{}
	q.Set("to", mailbox)
	q.Set("from", config.SiteMailFrom())
	q.Set("code", "0")
	q.Set("since", sinceVal)
	q.Set("timeout", strconv.Itoa(max(10, min(timeoutSeconds, 600))))
	status, body, err := m.get(m.BaseURL+"/api/wait?"+q.Encode(), time.Duration(timeoutSeconds+30)*time.Second, 256*1024)
	if err != nil {
		return "", err
	}
	if status == 404 {
		return "", nil
	}
	if status >= 400 {
		return "", fmt.Errorf("mailhub returned HTTP %d", status)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", err
	}
	links, _ := payload["links"].([]any)
	host := config.SiteLinkHost()
	for _, l := range links {
		if s, ok := l.(string); ok && strings.Contains(s, host) &&
			(strings.Contains(strings.ToLower(s), "verify") || strings.Contains(strings.ToLower(s), "token")) {
			return s, nil
		}
	}
	for _, l := range links {
		if s, ok := l.(string); ok && strings.Contains(s, host) {
			return s, nil
		}
	}
	return "", nil
}
