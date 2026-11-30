package common

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

func OwnedChannelAuthority(u *url.URL, scheme string) (string, error) {
	if u == nil || u.Scheme != scheme || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		strings.ContainsAny(u.Host, "%\\") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("invalid owned channel upstream origin")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("invalid owned channel upstream port")
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// OwnedChannelOrigin returns the canonical credential binding. Query parameters
// are valid on individual API calls, but may contain credentials on a stored URL.
func OwnedChannelOrigin(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(rawURL, "#") {
		return "", errors.New("invalid owned channel base URL")
	}
	return OwnedChannelAuthority(u, "https")
}
