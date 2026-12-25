package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPanelAuth(t *testing.T) {
	p, err := newWebPanel(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := p.routes()
	do := func(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expect := func(name string, w *httptest.ResponseRecorder, code int) {
		t.Helper()
		if w.Code != code {
			t.Errorf("%s: got %d, want %d", name, w.Code, code)
		}
	}

	expect("stats without login", do("GET", "/api/stats", "", nil), 401)
	expect("limit without login", do("POST", "/api/limit", "rate=1m", nil), 401)
	expect("stop without login", do("POST", "/api/stop", "", nil), 401)
	expect("wrong token", do("POST", "/api/login", "token=nope", nil), 401)
	expect("empty token", do("POST", "/api/login", "", nil), 401)
	if strings.Contains(do("GET", "/", "", nil).Body.String(), p.token) {
		t.Error("login page leaks the token")
	}

	w := do("POST", "/api/login", "token="+p.token, nil)
	expect("login", w, http.StatusNoContent)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatalf("want one HttpOnly cookie, got %v", cookies)
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	expect("stats with cookie", do("GET", "/api/stats", "", map[string]string{"Cookie": cookie}), 200)
	expect("stats with bearer", do("GET", "/api/stats", "", map[string]string{"Authorization": "Bearer " + p.token}), 200)
	expect("cross-origin stop", do("POST", "/api/stop", "", map[string]string{"Cookie": cookie, "Origin": "http://evil.test"}), 403)
}

func TestRateWaitKeepsIdleGuardAlive(t *testing.T) {
	c := &limitControl{}
	c.init(context.Background(), func() {}, 1000, 0)
	touched := 0
	c.waitRate(1600, func() { touched++ }) // 约 0.6s 的等待
	if touched < 2 {
		t.Fatalf("touch called %d times during the wait, want >= 2", touched)
	}
}
