package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

const usageFixture = `{"subscriptionType":"FREE","tier":{"name":"Muse Free"},"usage":{"state":"METERED","percentUsed":5,"resetsAt":1798790446},"topupBalance":160000000,"topupTotal":160000000,"topupRowValueLabel":"0% used (4B tokens left)"}`

func TestUsageSeparatesWeeklyAndExtraAndPreservesUnits(t *testing.T) {
	now := time.Now().UTC()
	u, err := parseAccountUsage(json.RawMessage(usageFixture), now)
	if err != nil {
		t.Fatal(err)
	}
	if u.Weekly.RemainingPercent == nil || *u.Weekly.RemainingPercent != 95 || u.Weekly.ResetsAt.Unix() != 1798790446 {
		t.Fatal("weekly balance or reset lost")
	}
	if u.Weekly.AbsoluteTokensAvailable {
		t.Fatal("weekly token total invented")
	}
	if u.Extra.RemainingTokens == nil || *u.Extra.RemainingTokens != 4e9 || !u.Extra.TokensAreRounded {
		t.Fatal("raw service credits confused with tokens")
	}
	if u.Extra.ExpiresAt != nil || u.Extra.SourceBreakdownAvailable {
		t.Fatal("expiration or reward source invented")
	}
	for _, label := range []string{"0% used (0 tokens left)", "25% used (750M tokens left)", "0% used (1,234 tokens left)"} {
		var object map[string]any
		_ = json.Unmarshal([]byte(usageFixture), &object)
		object["topupRowValueLabel"] = label
		raw, _ := json.Marshal(object)
		got, err := parseAccountUsage(raw, now)
		if err != nil || got.Extra.RemainingTokens == nil {
			t.Fatalf("valid balance not parsed %q", label)
		}
	}
	unknown, err := parseAccountUsage(json.RawMessage(`{"subscriptionType":"FREE","usage":{"state":"METERED","percentUsed":110},"topupBalance":999999999}`), now)
	if err != nil || unknown.Weekly.RemainingPercent != nil || unknown.Extra.RemainingTokens != nil {
		t.Fatal("unknown quantities turned into balances")
	}
}

func TestSubscriptionReadUsesOfficialReadActionAndRotatesCookies(t *testing.T) {
	var rotated bool
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/" || r.Header.Get("Sec-Fetch-Site") != "same-origin" || r.Header.Get("Next-Action") == "" {
			t.Error("incorrect subscription read request")
		}
		if cookie, err := r.Cookie("hatch_sess"); err != nil || cookie.Value != "test-session" {
			t.Error("missing account session")
		}
		http.SetCookie(w, &http.Cookie{Name: "hatch_sess", Value: "rotated-test-session"})
		w.Header().Set("Content-Type", "text/x-component")
		_, _ = w.Write([]byte("0:{\"a\":\"$@1\"}\n1:{\"success\":true,\"subscription\":" + usageFixture + "}\n"))
	}))
	defer site.Close()
	client := muse.NewClient(muse.Config{SiteURL: site.URL, Proxy: "direct"})
	defer client.Close()
	client.SetHooks(func(_ string, c map[string]string, _ map[string]int64) {
		rotated = c["hatch_sess"] == "rotated-test-session"
	}, nil)
	result, err := client.ReadSubscription(context.Background(), &muse.Account{ID: "test", Cookies: map[string]string{"hatch_sess": "test-session"}})
	if err != nil || !strings.Contains(string(result), "4B tokens left") || !rotated {
		t.Fatalf("subscription read failed %v", err)
	}
}

type usageEngine struct {
	*fakeEngine
	read func(context.Context, *muse.Account) (json.RawMessage, error)
}

func (e *usageEngine) ReadSubscription(ctx context.Context, a *muse.Account) (json.RawMessage, error) {
	return e.read(ctx, a)
}

func TestUsageCacheRetainsLastKnownBalanceOnFailure(t *testing.T) {
	m, fake := testManager(t)
	id := addAccount(t, m, "test@example.test", "upstream")
	fail := false
	m.engine = &usageEngine{fakeEngine: fake, read: func(context.Context, *muse.Account) (json.RawMessage, error) {
		if fail {
			return nil, errors.New("secret-cookie-and-raw-response")
		}
		return json.RawMessage(usageFixture), nil
	}}
	if err := m.refreshUsage(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	u := m.Status().Accounts[0].Usage
	*u.Weekly.RemainingPercent = 1
	if *m.Status().Accounts[0].Usage.Weekly.RemainingPercent != 95 {
		t.Fatal("public status mutated cached usage")
	}
	fail = true
	if err := m.refreshUsage(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	u = m.Status().Accounts[0].Usage
	if u.Error == "" || u.UpdatedAt == nil || *u.Extra.RemainingTokens != 4e9 || strings.Contains(u.Error, "secret") {
		t.Fatal("last known balance or redaction lost")
	}
	b := httpCall(t, m, "GET", "/api/status", "").Body.Bytes()
	if strings.Contains(string(b), "hatch_sess") {
		t.Fatal("session appeared in quota output")
	}
	response := httpCall(t, m, "POST", "/api/accounts/usage/refresh", `{"account_id":"unknown"}`)
	if response.Code != http.StatusNotFound {
		t.Fatal("unknown account refresh accepted")
	}
}
