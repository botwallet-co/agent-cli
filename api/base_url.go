package api

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// CheckBaseURL returns an error unless raw ("" for DefaultBaseURL) is a URL
// the API key may be sent to: https, or http on this machine for development.
func CheckBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("the Botwallet API URL is not a valid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		host := strings.ToLower(u.Hostname())
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return fmt.Errorf("the Botwallet API URL uses http (%s): the API key would travel unencrypted", u.Host)
	}
	return fmt.Errorf("the Botwallet API URL must start with https:// (got %q)", u.Scheme)
}
