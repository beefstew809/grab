package main

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// hostedServices are the Apprise services that always contact their own
// public API, whatever the rest of the URL says. Services that take a host
// name (json://, mailto://, gotify://, ...) would let any user make grab send
// requests to other machines on its network.
var hostedServices = []string{"tgram", "discord", "slack", "pover", "pbul", "prowl", "gchat",
	"wxteams", "join", "spush", "pushy"}

// harmlessOptions are the ?options users may set. Others can name a file, a
// URL or a different server.
var harmlessOptions = []string{"silent", "preview", "topic", "thread", "priority", "sound"}

// ntfy://name is a topic on ntfy.sh; with anything more, the name is a host.
var ntfyTopic = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}/?$`)

// allowedNotifyURL reports whether a user may save s and have grab send to it.
func allowedNotifyURL(s string) bool {
	// The URLs reach Apprise as lines of a config file, where these separate
	// entries.
	if len(s) > 1000 || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == ',' || r == 0x7f }) {
		return false
	}
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || rest == "" {
		return false
	}
	rest, query, _ := strings.Cut(rest, "?")
	opts, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	for k := range opts {
		if !slices.Contains(harmlessOptions, strings.ToLower(k)) {
			return false
		}
	}
	scheme = strings.ToLower(scheme)
	if scheme == "ntfy" || scheme == "ntfys" {
		return ntfyTopic.MatchString(rest)
	}
	return slices.Contains(hostedServices, scheme)
}
