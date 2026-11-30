package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if code := healthcheck(":" + port); code != 0 {
		t.Errorf("healthy server: exit %d", code)
	}
	if code := healthcheck("0.0.0.0:" + port); code != 0 {
		t.Errorf("host:port form: exit %d", code)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	_, port, _ = net.SplitHostPort(bad.Listener.Addr().String())
	if code := healthcheck(":" + port); code != 1 {
		t.Errorf("unhealthy server: exit %d", code)
	}

	l, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ = net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	if code := healthcheck(":" + port); code != 1 {
		t.Errorf("closed port: exit %d", code)
	}
	if code := healthcheck("nonsense"); code != 1 {
		t.Errorf("invalid addr: exit %d", code)
	}
}
