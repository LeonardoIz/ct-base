package https

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/supervisor"
)

func TestHTTPSProbe(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	if err := supervisor.CheckURL(srv.URL); err != nil {
		t.Fatal(err)
	}
	if !supervisor.Check(&config.Probe{HTTP: srv.URL + "/health"}) {
		t.Error("200 over TLS should pass")
	}
	if supervisor.Check(&config.Probe{HTTP: srv.URL + "/bad"}) {
		t.Error("503 should fail")
	}
}
