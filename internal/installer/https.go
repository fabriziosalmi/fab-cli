package installer

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

// CheckURL refuses plain HTTP, where anyone on the path can replace both a file
// and its checksum. This machine is the exception, for a local mirror.
func CheckURL(u *url.URL) error {
	if u.Scheme == "https" && u.Host != "" {
		return nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("refusing %s: only https is accepted", u.Redacted())
}

type httpsOnly struct{ next http.RoundTripper }

func (t httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := CheckURL(req.URL); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req)
}

// SecureClient returns client, or a new one, with the rule of CheckURL on every
// request it makes, the redirects included.
func SecureClient(client *http.Client, timeout time.Duration) *http.Client {
	out := http.Client{Timeout: timeout}
	if client != nil {
		out = *client
	}
	if out.Transport == nil {
		out.Transport = http.DefaultTransport
	}
	out.Transport = httpsOnly{out.Transport}
	return &out
}
