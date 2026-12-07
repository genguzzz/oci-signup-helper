package browser

// Port of backend/net_errors.py: structured network response error parser for the signup and
// CyberSource payment flows. Captures HTTP >= 400 responses and HTTP 200 bodies carrying known
// decline / risk codes, redacting secrets, card numbers, emails, phones and URL query strings.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/privacy"
)

var staticExtRE = regexp.MustCompile(`(?i)\.(?:js|mjs|css|map|png|jpe?g|gif|webp|svg|ico|woff2?|ttf|eot|otf|mp4|webm)$`)

// IgnoredHosts are never inspected.
var IgnoredHosts = []string{
	"fonts.googleapis.com",
	"fonts.gstatic.com",
	"imgs.hcaptcha.com",
	"newassets.hcaptcha.com",
	"js.hcaptcha.com",
	"www.google-analytics.com",
	"www.googletagmanager.com",
	"tags.tiqcdn.com",
	"omtrdc.net",
}

// CatalogEntry is one known error code.
type CatalogEntry struct{ Title, Category, Hint string }

// KnownErrorCatalog is KNOWN_ERROR_CATALOG.
var KnownErrorCatalog = map[string]CatalogEntry{
	"UCO_MAXIMUM_TRIES": {"OCI 付款尝试次数已达上限", "attempt_limit", "Oracle 已锁定本次注册的付款验证（UCO_MAXIMUM_TRIES）。继续重试只会更糟：停止任务，联系 oraclehelp_ww@oracle.com，或稍后换邮箱、卡和出口重新开始。"},
	"481":               {"CyberSource 481 · Decision Manager 风控拒付", "payment_risk", "发卡/支付风控 (481) 拦截，建议更换银行卡（如切 Visa）或更换干净住宅 IP 重试。"},
	"CSDM000":           {"OCI CSDM000 · 支付/注册风控拒绝", "risk_block", "触发 CyberSource Decision Manager 拒绝 (CSDM000)，建议切换银行卡或更换代理 IP/邮箱。"},
	"ABC":               {"OCI ABC · 账号注册/交易风控拒审", "signup_reject", "经典 OCI ABC 拒审错误（Transaction cannot be completed），建议切换银行卡或代理节点后重试。"},
	"475":               {"CyberSource 475 · 需要 3DS 身份验证", "payment_3ds", "发卡行要求 3-D Secure 验证，请在实时 noVNC 画面中手动完成弹窗验证。"},
	"476":               {"CyberSource 476 · 3DS 身份验证失败", "payment_3ds", "3DS 验证未通过，请确认短信/App 授权或更换免 3DS 卡片重试。"},
	"202":               {"CyberSource 202 · 卡片已过期", "payment_decline", "请检查卡片有效期 (MM/YYYY) 或更换有效银行卡。"},
	"203":               {"CyberSource 203 · 发卡行一般拒付", "payment_decline", "发卡行拒付 (203)，请确认支持国际美元预授权或直接切换另一张卡（如 Visa）。"},
	"204":               {"CyberSource 204 · 余额不足", "payment_decline", "卡内余额不足以通过预授权，请充值或更换其他银行卡。"},
	"205":               {"CyberSource 205 · 卡片被标记挂失/盗刷", "payment_decline", "卡片状态受限，请更换其他银行卡。"},
	"208":               {"CyberSource 208 · 卡片未激活或不支持该交易", "payment_decline", "该卡未开通外币/线上无卡预授权，请更换支持国际预授权的实体/Visa 卡。"},
	"210":               {"CyberSource 210 · 超出信用额度", "payment_decline", "卡片达到信用额度上限，请更换银行卡。"},
	"211":               {"CyberSource 211 · CVV 安全码错误", "payment_decline", "请在资料库中核对卡片安全码 (CVV) 后重试。"},
	"231":               {"CyberSource 231 · 卡号无效", "payment_decline", "卡号格式或 BIN 不被接受，请核对卡号或更换卡段。"},
	"232":               {"CyberSource 232 · 不支持的卡组织/卡类型", "payment_decline", "商户不支持该卡类型（如部分虚拟卡/预付卡），建议切换 Visa 实体卡。"},
	"233":               {"CyberSource 233 · 处理器拒绝", "payment_decline", "支付通道拒绝该笔验证，建议切换银行卡或稍后重试。"},
	"234":               {"CyberSource 234 · 商户配置错误", "payment_error", "支付通道返回 234，请重试或检查代理连通性。"},
	"236":               {"CyberSource 236 · 支付通道临时故障", "payment_error", "支付网关临时故障 (236)，可等待片刻后重试。"},
	"240":               {"CyberSource 240 · 卡组织选择与卡号不匹配", "payment_decline", "请确认卡片品牌（Visa/Mastercard/Amex/Discover）与卡号一致。"},
	"520":               {"CyberSource 520 · 风控拒付 (Smart Authorization)", "payment_risk", "触发智能风控拒付 (520)，建议更换银行卡或代理节点。"},
	"102":               {"CyberSource 102 · 字段校验失败", "payment_invalid", "账单地址、邮编或卡片字段格式不合要求，请核对账单信息。"},
	"104":               {"CyberSource 104 · 重复提交", "payment_duplicate", "短时间内重复提交了相同验证请求，请刷新页面后重试。"},
}

var (
	csdmRE         = regexp.MustCompile(`(?i)\b(CSDM\d{3,})\b`)
	reasonCodeRE   = regexp.MustCompile(`(?i)(?:reason_?code|decision_?reason_?code|error_?code|errorCode|replyCode)["'\s:=]+["']?([A-Za-z0-9_-]{2,20})["']?`)
	hiddenReasonRE = regexp.MustCompile(`(?i)name=["'](?:reason_code|decision_reason_code|decision)["'][^>]*value=["']([^"']+)["']`)
	abcCodeRE      = regexp.MustCompile(`(?i)(?:"(?:code|errorCode|error_code|error)"\s*:\s*"ABC"|error(?:Code)?[=:\s]+ABC\b|\bABC\s*[-:]\s*(?:transaction|unable|error))`)
	ociABCPhraseRE = regexp.MustCompile(`(?i)transaction\s+cannot\s+be\s+completed|unable\s+to\s+complete\s+your\s+request|error\s+processing\s+transaction`)
	wsRE           = regexp.MustCompile(`\s+`)
	tagRE          = regexp.MustCompile(`<[^>]+>`)
)

// utcISO mirrors datetime.now(timezone.utc).isoformat() with a Z suffix.
func utcISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000") + "Z"
}

// parseURLLoose parses like urllib.parse.urlparse would for the parts we use.
func parseURLLoose(raw string) (scheme, host, hostname, path string) {
	u, err := url.Parse(raw)
	if err == nil {
		return u.Scheme, u.Host, strings.ToLower(u.Hostname()), u.EscapedPath()
	}
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "://"); i > 0 {
		scheme = s[:i]
		rest := s[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			host, path = rest[:j], rest[j:]
		} else {
			host = rest
		}
		hostname = strings.ToLower(host)
		if k := strings.LastIndex(hostname, "@"); k >= 0 {
			hostname = hostname[k+1:]
		}
		if k := strings.LastIndex(hostname, ":"); k >= 0 && !strings.Contains(hostname, "]") {
			hostname = hostname[:k]
		}
		return
	}
	return "", "", "", s
}

// safeEndpoint returns scheme://host/path without query, fragment or credentials.
func safeEndpoint(raw string) string {
	scheme, host, _, path := parseURLLoose(strings.TrimSpace(raw))
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if scheme != "" && host != "" {
		return scheme + "://" + host + path
	}
	return path
}

// ShouldInspectResponse reports whether a response is worth inspecting for site/payment errors.
func ShouldInspectResponse(rawURL string, status int, contentType string) bool {
	raw := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return false
	}
	_, _, host, path := parseURLLoose(raw)
	path = strings.ToLower(path)
	if host == "" {
		return false
	}
	for _, h := range IgnoredHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return false
		}
	}
	if staticExtRE.MatchString(path) {
		return false
	}
	if status >= 400 {
		return true
	}
	ct := strings.ToLower(contentType)
	for _, k := range []string{"json", "text/html", "text/plain", "xml", "form-urlencoded"} {
		if strings.Contains(ct, k) {
			relevantHost := containsAny(host, "oracle", "cybersource", "cardinalcommerce", "payment", "checkout", "signup", "identity", "cloud")
			relevantPath := containsAny(path, "signup", "sign-up", "payment", "pay", "card", "verify", "tenant", "account",
				"create", "submit", "confirm", "decision", "silent", "receipt", "callback", "api")
			return relevantHost && relevantPath
		}
	}
	return false
}

func containsAny(s string, subs ...string) bool {
	for _, k := range subs {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// ordered JSON values (Python dicts keep insertion order, and the walk below depends on it).
type kv struct {
	k string
	v any
}
type ordObj []kv

func decodeOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := ordObj{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				v, err := decodeOrdered(dec)
				if err != nil {
					return nil, err
				}
				obj = append(obj, kv{key, v})
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeOrdered(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

func parseOrderedJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

// scalarStr returns str(v) for JSON str / int / bool values (Python isinstance(v, (str, int))).
func scalarStr(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		if t {
			return "True", true
		}
		return "False", true
	case json.Number:
		s := t.String()
		if strings.ContainsAny(s, ".eE") {
			return "", false
		}
		return s, true
	}
	return "", false
}

func extractFromJSON(obj any) (code, decision, message string) {
	var walk func(node any, depth int)
	walk = func(node any, depth int) {
		if depth > 5 {
			return
		}
		switch n := node.(type) {
		case ordObj:
			for _, item := range n {
				kl := strings.ToLower(item.k)
				if sv0, ok := scalarStr(item.v); ok && strings.TrimSpace(sv0) != "" {
					sv := strings.TrimSpace(sv0)
					switch {
					case kl == "reason_code" || kl == "reasoncode" || kl == "decision_reason_code" || kl == "errorcode" || kl == "error_code" || kl == "code":
						_, known := KnownErrorCatalog[sv]
						if code == "" || strings.HasPrefix(strings.ToUpper(sv), "CSDM") || known {
							code = sv
						}
					case (kl == "decision" || kl == "status" || kl == "result") && inSet(strings.ToUpper(sv), "REJECT", "DECLINE", "DECLINED", "ERROR", "REVIEW", "FAILED"):
						decision = strings.ToUpper(sv)
					case inSet(kl, "message", "errormessage", "error_message", "detail", "description", "reason", "statusmessage", "error"):
						if message == "" || utf8.RuneCountInString(sv) > utf8.RuneCountInString(message) {
							message = sv
						}
					}
				} else {
					switch item.v.(type) {
					case ordObj, []any:
						walk(item.v, depth+1)
					}
				}
			}
		case []any:
			for i, it := range n {
				if i >= 10 {
					break
				}
				walk(it, depth+1)
			}
		}
	}
	walk(obj, 0)
	return
}

func inSet(s string, set ...string) bool {
	for _, x := range set {
		if s == x {
			return true
		}
	}
	return false
}

func lookupCatalog(code string, httpStatus int) CatalogEntry {
	up := strings.ToUpper(code)
	if e, ok := KnownErrorCatalog[up]; ok {
		return e
	}
	if strings.HasPrefix(up, "CSDM") {
		return CatalogEntry{
			Title:    fmt.Sprintf("OCI %s · 风控拦截", up),
			Category: "risk_block",
			Hint:     fmt.Sprintf("触发 OCI/CyberSource 风控代码 %s，建议切换银行卡或更换干净代理 IP。", up),
		}
	}
	switch {
	case httpStatus == 429:
		return CatalogEntry{"HTTP 429 · 请求过于频繁", "rate_limit", "当前 IP 触发频率限制，建议切换代理节点或稍等片刻后重试。"}
	case httpStatus == 403:
		return CatalogEntry{"HTTP 403 · 拒绝访问 / WAF 风控", "risk_block", "目标接口返回 403，可能为 IP 风控或会话过期，建议检查代理 IP 或重新打开页面。"}
	case httpStatus >= 500:
		return CatalogEntry{fmt.Sprintf("HTTP %d · 上游服务端错误", httpStatus), "server_error", "目标服务端暂时异常，可稍等后点击重试当前阶段。"}
	}
	shown := code
	if shown == "" {
		shown = fmt.Sprintf("HTTP_%d", httpStatus)
	}
	return CatalogEntry{fmt.Sprintf("接口错误 (%s)", shown), "api_error", "请查看错误详情与实时浏览器画面，必要时更换卡片或代理重试。"}
}

func runeSlice(s string, from, to int) string {
	r := []rune(s)
	from = max(0, min(from, len(r)))
	to = max(from, min(to, len(r)))
	return string(r[from:to])
}

func runeTrunc(s string, n int) string { return runeSlice(s, 0, n) }

func isKnownCode(c string) bool {
	up := strings.ToUpper(c)
	_, ok := KnownErrorCatalog[up]
	return ok || strings.HasPrefix(up, "CSDM") || up == "ABC"
}

// ParseNetworkError parses an HTTP response into a structured, redacted error, or nil.
func ParseNetworkError(rawURL string, status int, contentType, bodyText, stage string) map[string]any {
	endpoint := safeEndpoint(rawURL)
	rawBody := runeTrunc(bodyText, 32768)
	code, decision, message := "", "", ""

	stripped := strings.TrimSpace(rawBody)
	if strings.HasPrefix(stripped, "{") || strings.HasPrefix(stripped, "[") {
		if v, ok := parseOrderedJSON(stripped); ok {
			code, decision, message = extractFromJSON(v)
		}
	}
	if strings.Contains(strings.ToUpper(rawBody), "UCO_MAXIMUM_TRIES") {
		code = "UCO_MAXIMUM_TRIES"
	}
	csdmLoc := csdmRE.FindStringSubmatchIndex(rawBody)
	if csdmLoc != nil {
		code = strings.ToUpper(rawBody[csdmLoc[2]:csdmLoc[3]])
	}
	if _, known := KnownErrorCatalog[code]; code == "" || !known {
		for _, m := range hiddenReasonRE.FindAllStringSubmatch(rawBody, -1) {
			val := strings.ToUpper(strings.TrimSpace(m[1]))
			if inSet(val, "REJECT", "DECLINE", "ERROR", "REVIEW") {
				decision = val
			} else if _, ok := KnownErrorCatalog[val]; ok || strings.HasPrefix(val, "CSDM") {
				code = val
			}
		}
		if code == "" {
			if m := reasonCodeRE.FindStringSubmatch(rawBody); m != nil {
				cand := strings.ToUpper(strings.TrimSpace(m[1]))
				if _, ok := KnownErrorCatalog[cand]; ok || strings.HasPrefix(cand, "CSDM") || cand == "ABC" {
					code = cand
				}
			}
		}
	}
	if code == "" && (abcCodeRE.MatchString(rawBody) || (ociABCPhraseRE.MatchString(rawBody) &&
		(strings.Contains(strings.ToLower(rawBody), "abc") || strings.Contains(strings.ToLower(endpoint), "oracle")))) {
		code = "ABC"
		if message == "" {
			if m := ociABCPhraseRE.FindString(rawBody); m != "" {
				message = m
			}
		}
	}

	if status < 400 && !(code != "" && isKnownCode(code)) && !inSet(decision, "REJECT", "DECLINE", "DECLINED", "ERROR", "FAILED") {
		return nil
	}
	// Benign HTTP 200 reason_code=100 (CyberSource ACCEPT).
	if status < 400 && code == "100" && !inSet(decision, "REJECT", "DECLINE", "ERROR") {
		return nil
	}
	// Benign /states lookup 400/404 for countries without a state list.
	_, _, _, epPath := parseURLLoose(endpoint)
	epPath = strings.ToLower(strings.TrimRight(epPath, "/"))
	if (status == 400 || status == 404) && strings.HasSuffix(epPath, "/states") {
		combined := strings.ToLower(message + " " + rawBody)
		if strings.Contains(combined, "countryid is not supported") || strings.Contains(combined, "country is not supported") {
			return nil
		}
	}

	finalCode := code
	if finalCode == "" {
		finalCode = decision
	}
	if finalCode == "" {
		finalCode = fmt.Sprintf("HTTP_%d", status)
	}
	finalCode = strings.ToUpper(finalCode)
	meta := lookupCatalog(finalCode, status)

	if message == "" {
		if stripped != "" && !strings.HasPrefix(stripped, "<") {
			message = runeTrunc(wsRE.ReplaceAllString(stripped, " "), 220)
		} else if csdmLoc != nil {
			startR := utf8.RuneCountInString(rawBody[:csdmLoc[0]]) - 60
			endR := utf8.RuneCountInString(rawBody[:csdmLoc[1]]) + 120
			msg := tagRE.ReplaceAllString(runeSlice(rawBody, startR, endR), " ")
			message = runeTrunc(strings.TrimSpace(wsRE.ReplaceAllString(msg, " ")), 220)
		} else {
			message = fmt.Sprintf("HTTP %d from %s", status, endpoint)
		}
	}
	return map[string]any{
		"code":        finalCode,
		"http_status": status,
		"title":       meta.Title,
		"category":    meta.Category,
		"endpoint":    endpoint,
		"message":     runeTrunc(privacy.RedactText(message), 240),
		"hint":        meta.Hint,
		"stage":       stage,
		"at":          utcISO(),
	}
}
