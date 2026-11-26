package engine

import (
	"net/url"
	"strings"
)

// InputURL is an Astra style address: format://addr#opt=val&flag
type InputURL struct {
	Raw    string
	Format string
	Addr   string // everything between :// and #
	Opts   url.Values
}

func ParseInput(s string) InputURL {
	u := InputURL{Raw: s, Opts: url.Values{}}
	if i := strings.Index(s, "#"); i >= 0 {
		q, _ := url.ParseQuery(s[i+1:])
		u.Opts = q
		s = s[:i]
	}
	if i := strings.Index(s, "://"); i >= 0 {
		u.Format = strings.ToLower(s[:i])
		u.Addr = s[i+3:]
	} else {
		u.Addr = s
	}
	return u
}

func (u InputURL) Opt(k string) string { return u.Opts.Get(k) }

func (u InputURL) Flag(k string) bool {
	if _, ok := u.Opts[k]; !ok {
		return false
	}
	v := u.Opts.Get(k)
	return v == "" || v == "1" || v == "true"
}

// HTTPURL rebuilds the network address for http/https inputs (the fragment holds options).
func (u InputURL) HTTPURL() string { return u.Format + "://" + u.Addr }
