package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testBase, _ = url.Parse("https://grab.example.com")

func TestNotifyURLsOnlyHostedServices(t *testing.T) {
	good := []string{"tgram://123:abc/456", "TGRAM://123:abc/456", "tgram://123:abc/456/?silent=yes&topic=5",
		"discord://1/x", "slack://A/B/C/#general", "ntfy://my-topic", "ntfys://my_topic/", "ntfy://topic?priority=high"}
	bad := []string{"json://metube:8081/add", "jsons://x/", "xml://other-app:8080", "form://other-app:8080", "mailto://u:p@example.com?smtp=metube",
		"gotify://host/token", "https://discord.com/api/webhooks/1/x", "ntfy://metube:8081", "ntfy://metube/add", "ntfy://u:p@host",
		"ntfy://host.example.com", "ntfy://topic?mode=private", "ntfy://topic?attach=file:///data/grab.sqlite3",
		"tgram://1:a/2?template=/etc/passwd", "tgram://1:a/2?redirect=yes", "tgram://1:a/2?+X-Test=1",
		"tgram://1:a/2\njson://metube", "tgram://1:a/2,json://metube", "tgram://1:a/2 json://metube", "include http://metube", "tgram://", "a=tgram://1:a/2"}
	e, fs := settingsEnv(t, "oidc")
	u, tok := e.user(t, "alex", false)
	for _, s := range good {
		if !allowedNotifyURL(s) {
			t.Errorf("refused %q", s)
		}
	}
	for _, s := range bad {
		if allowedNotifyURL(s) {
			t.Errorf("allowed %q", s)
		}
	}
	w := e.req(t, tok, "PUT", "/api/me/notify", `{"urls":["json://metube:8081/SECRETPART"]}`)
	if w.Code != 400 || strings.Contains(w.Body.String(), "SECRETPART") {
		t.Errorf("save: %d %s", w.Code, w.Body)
	}
	// One saved by an older version is not sent to either.
	e.st.SetNotifyURLs(u.ID, []string{"json://metube:8081/add", "tgram://1:a/2"})
	if w := e.req(t, tok, "POST", "/api/me/notify/test", ""); w.Code != 204 {
		t.Fatalf("test: %d %s", w.Code, w.Body)
	}
	e.notifier.Notify(context.Background(), Download{ID: "x", UserID: u.ID, Status: "finished"}, "")
	for _, s := range fs.got {
		if len(s.urls) != 1 || s.urls[0] != "tgram://1:a/2" {
			t.Errorf("sent to %v", s.urls)
		}
	}
	if len(fs.got) != 2 {
		t.Errorf("%d messages, want 2", len(fs.got))
	}
	e.notifier.AnyURL = true
	if w := e.req(t, tok, "PUT", "/api/me/notify", `{"urls":["json://my-server/hook"]}`); w.Code != 204 {
		t.Errorf("NOTIFY_ANY_URL: %d", w.Code)
	}
}

func TestDeniedLoginRevokesAccess(t *testing.T) {
	e := newAuthEnv(t, "grab-users")
	e.idp.set("sub-alice", "alice", []string{"grab-users", "grab-admins"})
	e.login(t, "/")
	tok, _, _ := e.st.CreateToken("sub-alice", "phone")
	other, _ := e.st.CreateSession("sub-alice", time.Hour)
	e.st.UpsertUser("sub-bob", "bob", false)
	bob, _, _ := e.st.CreateToken("sub-bob", "phone")

	e.idp.set("sub-alice", "alice", []string{"something-else"})
	if r := e.login(t, "/"); r.StatusCode != 403 {
		t.Fatalf("login: %d", r.StatusCode)
	}
	if _, err := e.st.TokenUser(tok); err == nil {
		t.Error("token still works")
	}
	if _, err := e.st.SessionUser(other); err == nil {
		t.Error("another browser's session still works")
	}
	if u, _ := e.st.UserByID("sub-alice"); u.Admin {
		t.Error("still an admin")
	}
	if _, err := e.st.TokenUser(bob); err != nil {
		t.Error("someone else's token was revoked")
	}
}

func TestAdminRevokesUser(t *testing.T) {
	e, _ := settingsEnv(t, "oidc")
	admin, atok := e.user(t, "ada", true)
	bob, btok := e.user(t, "bob", false)
	if w := e.req(t, btok, "GET", "/api/users", ""); w.Code != 403 {
		t.Errorf("non-admin list: %d", w.Code)
	}
	if w := e.req(t, btok, "POST", "/api/users/"+admin.ID+"/revoke", ""); w.Code != 403 {
		t.Errorf("non-admin revoke: %d", w.Code)
	}
	w := e.req(t, atok, "GET", "/api/users", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"bob","admin":false,"sessions":0,"tokens":1`) ||
		strings.Contains(w.Body.String(), `"local"`) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	if w := e.req(t, atok, "POST", "/api/users/"+admin.ID+"/revoke", ""); w.Code != 409 {
		t.Errorf("revoking yourself: %d", w.Code)
	}
	if w := e.req(t, atok, "POST", "/api/users/nobody/revoke", ""); w.Code != 404 {
		t.Errorf("unknown: %d", w.Code)
	}
	if w := e.req(t, atok, "POST", "/api/users/"+bob.ID+"/revoke", ""); w.Code != 204 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := e.req(t, btok, "GET", "/api/me", ""); w.Code != 401 {
		t.Errorf("revoked token: %d", w.Code)
	}
}

func TestNoLoginModeChecksOrigin(t *testing.T) {
	st, _ := testStore(t)
	a, err := NewNoAuth(st, testBase)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, c := range []struct {
		origin, site string
		want         int
	}{
		{"https://evil.example", "", 403}, {"null", "", 403}, {"", "cross-site", 403}, {"http://10.0.0.5:8080", "cross-site", 403},
		{"https://grab.example.com", "same-origin", 200}, {"http://10.0.0.5:8080", "", 200}, {"", "", 200},
	} {
		r := httptest.NewRequest("POST", "http://10.0.0.5:8080/api/downloads", nil)
		r.Header.Set("Origin", c.origin)
		r.Header.Set("Sec-Fetch-Site", c.site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: got %d", c, w.Code)
		}
	}
}

func TestLocalTokensEndWithOIDC(t *testing.T) {
	e := newAuthEnv(t, "grab-users")
	NewNoAuth(e.st, testBase)
	tok, _, _ := e.st.CreateToken(localUserID, "old")
	if _, err := NewOIDCAuth(context.Background(), e.cfg, e.st); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.TokenUser(tok); err == nil {
		t.Error("a token from AUTH=none still works")
	}
}

func TestPrivateLinksRefused(t *testing.T) {
	lookup := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "sneaky.example.com" {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	for _, l := range []string{"http://127.0.0.1/", "http://10.1.2.3/x", "http://172.16.1.1", "http://169.254.169.254/latest", "http://100.100.1.1/",
		"http://[::1]/", "http://[::ffff:10.0.0.1]/", "http://[fd00::1]/", "http://[64:ff9b::a00:1]/", "http://0.0.0.0/", "http://2130706433/", "http://0x7f.1/",
		"http://127.1/", "http://metube:8081/", "http://localhost/", "http://LOCALHOST./", "http://printer.local/", "http://x.internal/", "http://u@10.0.0.1/", "http://sneaky.example.com/"} {
		if checkPublicLink(context.Background(), lookup, l) == nil {
			t.Errorf("allowed %s", l)
		}
	}
	for _, l := range []string{"https://youtu.be/x", "https://93.184.216.34/x", "https://www.youtube.com:443/watch?v=1", "https://[2606:4700::1111]/"} {
		if err := checkPublicLink(context.Background(), lookup, l); err != nil {
			t.Errorf("%s: %v", l, err)
		}
	}
	e := newGrabEnv(t)
	_, tok := e.user(t, "alex", false)
	if w := e.req(t, tok, "POST", "/api/downloads", `{"url":"http://metube:8081/"}`); w.Code != 400 {
		t.Errorf("submit: %d", w.Code)
	}
}

func TestShareSheetGetsAOneTimeCode(t *testing.T) {
	h := (&App{Static: staticFS(), SecureCookies: true}).Routes()
	post := func(site string) (url.Values, []*http.Cookie) {
		r := httptest.NewRequest("POST", "/share", strings.NewReader("text=look+https%3A%2F%2Fyoutu.be%2Fx&share=forged"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		loc, err := w.Result().Location()
		if w.Code != 303 || err != nil || loc.Path != "/" || loc.Host != "" {
			t.Fatalf("%q: %d %v", site, w.Code, loc)
		}
		return loc.Query(), w.Result().Cookies()
	}
	q, cs := post("none")
	if len(cs) != 1 || cs[0].Value == "" || cs[0].Value != q.Get("share") || !cs[0].Secure || q.Get("text") != "look https://youtu.be/x" {
		t.Errorf("share: %v %v", q, cs)
	}
	if q, cs := post("cross-site"); len(cs) != 0 || q.Has("share") {
		t.Errorf("another site's form got a code: %v %v", q, cs)
	}
}

func TestSecurityHeadersEverywhere(t *testing.T) {
	h := (&App{Static: staticFS()}).Routes()
	for _, p := range []string{"/", "/sw.js", "/api/me", "/healthz", "/nope"} {
		hd := get(t, h, p).Header()
		if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") == "" || !strings.Contains(hd.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: %v", p, hd)
		}
	}
	for _, f := range []string{"index.html", "diag.html"} {
		b, err := webFS.ReadFile("web/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(b); strings.Contains(s, "<script>") || strings.Contains(s, "style=") {
			t.Errorf("%s has inline code, which the content policy blocks", f)
		}
	}
}

func TestPlaylistFilesAreNotRead(t *testing.T) {
	dir := t.TempDir()
	video, err := os.ReadFile(fixture(t, "h264.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "other.mp4"), video, 0o644)
	for name, body := range map[string]string{
		"concat.mp4": "ffconcat version 1.0\nfile other.mp4\n",
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o644)
		// Without the limits ffprobe does follow it, so the checks below mean something.
		if err := exec.Command("ffprobe", "-v", "error", p).Run(); err != nil {
			t.Fatalf("%s is not a working playlist: %v", name, err)
		}
		if pr, err := NewFFprobe("ffprobe").Probe(context.Background(), p); err == nil {
			t.Errorf("ffprobe read %s: %+v", name, pr)
		}
		for _, a := range []Action{ActionRemux, ActionTranscode} {
			out := filepath.Join(dir, "out.tmp")
			if exec.Command("ffmpeg", ffmpegArgs(EncX264, "", p, out, Decision{Action: a})...).Run() == nil {
				t.Errorf("ffmpeg converted %s", name)
			}
		}
	}
}

func TestConvertLimit(t *testing.T) {
	for s, want := range map[float64]time.Duration{-5: 30 * time.Minute, 600: 90 * time.Minute, 1e12: 12 * time.Hour} {
		if got := convertLimit(s); got != want {
			t.Errorf("%v s: %v, want %v", s, got, want)
		}
	}
}
