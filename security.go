package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const contentPolicy = "default-src 'self'; img-src 'self' data: blob:; object-src 'none'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// ---- links to private addresses ----

var errPrivateLink = errors.New("links to private addresses aren't allowed")

// Not covered by netip's own checks: shared (carrier and VPN) space, "this
// network", and the ranges that wrap an IPv4 address in an IPv6 one.
var otherPrivate = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("2002::/16"),
}

func privateAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return true
	}
	for _, p := range otherPrivate {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Lookup resolves a host name (net.Resolver.LookupNetIP).
type Lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)

// checkPublicLink is an early check, so an obviously internal link fails with a
// clear message. The downloader resolves the name again and follows redirects,
// so it still needs its own guard. A name that doesn't resolve is let through:
// the downloader reports that better.
func checkPublicLink(ctx context.Context, lookup Lookup, link string) error {
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return errors.New("that link isn't valid")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if a, err := netip.ParseAddr(host); err == nil {
		if privateAddr(a) {
			return errPrivateLink
		}
		return nil
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	// One-word names are local machines or containers. No public domain ends in
	// a number: that is an IP address in an unusual spelling (0x7f.1, 127.1).
	if len(labels) == 1 || last == "" || (last[0] >= '0' && last[0] <= '9') {
		return errPrivateLink
	}
	switch last {
	case "localhost", "local", "internal", "lan", "home", "arpa":
		return errPrivateLink
	}
	if lookup == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, _ := lookup(ctx, "ip", host)
	for _, a := range addrs {
		if privateAddr(a) {
			return errPrivateLink
		}
	}
	return nil
}

// ---- the phone's share sheet ----

const (
	shareCookie = "grab_share"
	shareTTL    = 2 * time.Minute
)

// share receives the installed app's share sheet and shows the page. A link
// anyone can send must not start a download by itself, but a share should, so
// a share carries a one-time code in both the address and a cookie, which a
// link can't do.
func (a *App) share(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	q := url.Values{}
	for _, k := range []string{"title", "text", "url"} {
		if v := r.PostForm.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	// A form on another website can post here too; that only fills in the link.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "cross-site" && site != "same-site" {
		code := randHex(8)
		q.Set("share", code)
		// The page reads and clears it, so it is not HttpOnly.
		http.SetCookie(w, &http.Cookie{Name: shareCookie, Value: code, Path: "/", MaxAge: int(shareTTL / time.Second),
			Secure: a.SecureCookies, SameSite: http.SameSiteLaxMode})
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", "/?"+q.Encode())
	w.WriteHeader(http.StatusSeeOther)
}

// ---- users (admins only) ----

// requireAdmin refuses non-admins, and AUTH=none, where there is only one user.
func (a *App) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !viewer(r).Admin || a.notifyMode() != "oidc" {
			apiError(w, http.StatusForbidden, "admins only")
			return
		}
		h(w, r)
	}
}

func (a *App) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.Store.UserAccess()
	if err != nil {
		log.Printf("api: list users: %v", err)
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, users)
}

// revokeUser signs a user out everywhere and deletes their API tokens. Whether
// they can sign in again is up to the identity provider.
func (a *App) revokeUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == viewer(r).ID {
		apiError(w, http.StatusConflict, "that's you: use Log out")
		return
	}
	switch err := a.Store.RevokeUser(id); {
	case errors.Is(err, ErrNotFound):
		apiError(w, http.StatusNotFound, "not found")
	case err != nil:
		log.Printf("api: revoke user: %v", err)
		apiError(w, http.StatusInternalServerError, "internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
