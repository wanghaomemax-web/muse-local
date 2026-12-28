package account

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

// UNKNOWN is now returned by Muse for some running VMs. Only a successfully
// authenticated gateway determines connectivity, never the status value alone.
func TestUnknownVMStateProbesGatewayAfterWake(t *testing.T) {
	for _, state := range []string{"UNKNOWN", "STOPPED"} {
		t.Run(state, func(t *testing.T) {
			var wakeCalls, tokenCalls, gatewayCalls atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/session":
					_ = json.NewEncoder(w).Encode(map[string]string{"status": "assigned", "vm_id": "test-vm", "vm_state": state, "endpoint_url": "test-endpoint"})
				case "/api/hatch/vm/wake":
					wakeCalls.Add(1)
					_, _ = w.Write([]byte(`{}`))
				case "/api/hatch/token":
					tokenCalls.Add(1)
					_, _ = w.Write([]byte(`{"token":"synthetic-test-token"}`))
				case "/api/hatch/noise-notary-token":
					_, _ = w.Write([]byte(`{}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer site.Close()
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gatewayCalls.Add(1)
				http.Error(w, "synthetic gateway deliberately rejects upgrade", http.StatusForbidden)
			}))
			defer gateway.Close()
			client := muse.NewClient(muse.Config{SiteURL: site.URL, GatewayURL: "ws" + strings.TrimPrefix(gateway.URL, "http"), Proxy: "direct", DataDir: t.TempDir()})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := client.Chat(ctx, &muse.Account{ID: "test", Cookies: map[string]string{"hatch_sess": "synthetic-session"}}, "test", nil, nil)
			if err == nil || result != nil {
				t.Fatal("rejected gateway unexpectedly became a successful chat")
			}
			if wakeCalls.Load() == 0 {
				t.Fatal("wake was not requested")
			}
			if state == "UNKNOWN" && (tokenCalls.Load() == 0 || gatewayCalls.Load() == 0) {
				t.Fatal("UNKNOWN state prevented an authenticated gateway attempt")
			}
			if state == "STOPPED" && (tokenCalls.Load() != 0 || gatewayCalls.Load() != 0) {
				t.Fatal("STOPPED state incorrectly proceeded to gateway")
			}
		})
	}
}
