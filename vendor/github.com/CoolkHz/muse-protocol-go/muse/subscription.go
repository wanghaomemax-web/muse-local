package muse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// ReadSubscription reads the same account usage summary as Muse's settings.
// It does not submit a generation or change the subscription.
func (e *ProtoEngine) ReadSubscription(ctx context.Context, acc *Account) (json.RawMessage, error) {
	if acc == nil || acc.ID == "" || len(MissingCookies(acc.Cookies)) != 0 {
		return nil, errf(KindAuth, "Muse session required")
	}
	if err := e.cfg.Validate(); err != nil {
		return nil, err
	}
	client := httpClient(e.proxyFor(acc), 30*time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.SiteURL+"/", strings.NewReader(`[{"includeAgreement":false}]`))
	if err != nil {
		return nil, BadRequest("could not create subscription request")
	}
	setHeaders(req, e.cfg.SiteURL, acc.Cookies)
	req.Header.Set("Next-Action", "40c985ea28ddf1a46e03882544f090568fddef8571")
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	req.Header.Set("Accept", "text/x-component")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	resp, err := client.Do(req)
	if err != nil {
		return nil, wrap(KindTransient, "could not read subscription", err)
	}
	defer resp.Body.Close()
	cookies, expires := map[string]string{}, map[string]int64{}
	for k, v := range acc.Cookies {
		cookies[k] = v
	}
	for k, v := range acc.CookieExpires {
		expires[k] = v
	}
	mergeSetCookies(resp, cookies, expires)
	if len(resp.Cookies()) > 0 && e.onCookies != nil {
		e.onCookies(acc.ID, cookies, expires)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errf(KindAuth, "subscription session rejected")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, errf(KindRateLimit, "subscription request rate limited")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errf(KindTransient, "subscription request unavailable (HTTP %d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(data) > 2<<20 {
		return nil, errf(KindTransient, "invalid subscription response")
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		_, line, ok := bytes.Cut(scanner.Bytes(), []byte(":"))
		if !ok {
			continue
		}
		var record struct {
			Success      bool            `json:"success"`
			Subscription json.RawMessage `json:"subscription"`
		}
		if json.Unmarshal(line, &record) == nil && record.Success && len(record.Subscription) > 0 && string(record.Subscription) != "null" {
			return record.Subscription, nil
		}
	}
	return nil, errf(KindTransient, "subscription response format changed")
}
