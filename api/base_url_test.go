package api

import "testing"

func TestCheckBaseURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"":                                true,
		DefaultBaseURL:                    true,
		"https://staging.example.com/v1":  true,
		"http://localhost:54321/v1":       true,
		"http://127.0.0.1:8000":           true,
		"http://[::1]:8000":               true,
		"http://api.botwallet.co/v1":      false,
		"http://localhost.example.com/v1": false,
		"http://10.0.0.5/v1":              false,
		"ftp://api.botwallet.co":          false,
		"api.botwallet.co/v1":             false,
		"https://":                        false,
	} {
		if err := CheckBaseURL(raw); (err == nil) != ok {
			t.Errorf("CheckBaseURL(%q) = %v, want ok = %v", raw, err, ok)
		}
	}
}
