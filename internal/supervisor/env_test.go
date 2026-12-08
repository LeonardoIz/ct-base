package supervisor

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
)

func TestHTTPOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	if !httpOK(srv.URL + "/health?x=1") {
		t.Error("200 should be ready")
	}
	if httpOK(srv.URL + "/bad") {
		t.Error("503 should not be ready")
	}
	srv.Close()
	if httpOK(srv.URL) {
		t.Error("closed server should not be ready")
	}
}

func TestLoadFileEnv(t *testing.T) {
	dir := t.TempDir() + "/"
	secretsDir = dir
	os.WriteFile(dir+"pw", []byte("s3cret\n"), 0o600)
	t.Setenv("DB_PASSWORD_FILE", dir+"pw")
	t.Setenv("FILE__TOKEN", dir+"pw")
	t.Setenv("SSL_CERT_FILE", "/etc/ssl/cert.pem") // not under the secrets dir: left alone
	if err := LoadFileEnv(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DB_PASSWORD") != "s3cret" || os.Getenv("TOKEN") != "s3cret" {
		t.Fatalf("DB_PASSWORD=%q TOKEN=%q", os.Getenv("DB_PASSWORD"), os.Getenv("TOKEN"))
	}
	if _, ok := os.LookupEnv("DB_PASSWORD_FILE"); ok || os.Getenv("SSL_CERT_FILE") != "/etc/ssl/cert.pem" || os.Getenv("SSL_CERT") != "" {
		t.Fatal("wrong variables kept or removed")
	}
}

func TestRing(t *testing.T) {
	var r ring
	for i := range ringSize + 5 {
		r.add(strconv.Itoa(i))
	}
	got := r.last(3)
	if len(got) != 3 || got[0] != strconv.Itoa(ringSize+2) || got[2] != strconv.Itoa(ringSize+4) {
		t.Fatalf("got %v", got)
	}
}
