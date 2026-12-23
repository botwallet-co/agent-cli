package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The rules that need the server's replies are tested with the same fixture
// in package cmd (agreed_transfer_test.go).

func TestAgreedFixtureRecords(t *testing.T) {
	data, err := os.ReadFile("testdata/agreed-transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Records []struct {
			Name   string          `json:"name"`
			Valid  bool            `json:"valid"`
			Record json.RawMessage `json:"record"`
		} `json:"records"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Records) == 0 {
		t.Fatal("no records in the fixture")
	}
	for _, c := range fixture.Records {
		path := filepath.Join(t.TempDir(), "r.json")
		if err := os.WriteFile(path, c.Record, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readAgreed(path)
		if (err == nil) != c.Valid {
			t.Errorf("%s: error = %v, want valid = %v", c.Name, err, c.Valid)
			continue
		}
		if !c.Valid {
			continue
		}
		// Written again, it is the same JSON
		written, _ := json.Marshal(got)
		var a, b interface{}
		_ = json.Unmarshal(written, &a)
		_ = json.Unmarshal(c.Record, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: written as %s", c.Name, written)
		}
	}
}

func agreedExample(id string) AgreedTransfer {
	return AgreedTransfer{ID: id, Kind: AgreedPayment, RecipientInput: "@bob",
		Recipient: "7xKXtg2CW87d97TXJSDpbD5jBkheTqA83TZRuJosgAsU", Amount: 10_000_000, Fee: 100_000}
}

func TestAgreedTransferLifeCycle(t *testing.T) {
	t.Setenv(ConfigDirEnv, t.TempDir())
	dir, err := ResolveConfigDir()
	if err != nil {
		t.Fatal(err)
	}

	if got, err := LoadAgreedTransfer("tx-1"); got != nil || err != nil {
		t.Fatalf("before saving: %v, %v", got, err)
	}
	if err := SaveAgreedTransfer(agreedExample("tx-1")); err != nil {
		t.Fatal(err)
	}
	got, err := LoadAgreedTransfer("tx-1")
	if err != nil || got == nil || got.Amount != 10_000_000 || got.ExpiresAt.Sub(got.CreatedAt) != AgreedTTL {
		t.Fatalf("saved record = %+v, %v", got, err)
	}

	// An expired record counts as none, and the next save deletes it. So does
	// it with a file it can't read once that is old.
	old := agreedExample("tx-old")
	old.CreatedAt = time.Now().Add(-3 * time.Hour)
	old.ExpiresAt = time.Now().Add(-time.Hour)
	if err := SaveAgreedTransfer(old); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadAgreedTransfer("tx-old"); got != nil || err != nil {
		t.Errorf("expired record = %+v, %v", got, err)
	}
	for name, age := range map[string]time.Duration{"new-format": 0, "ancient": 8 * 24 * time.Hour} {
		path := filepath.Join(dir.AgreedDir(), name+".json")
		if err := os.WriteFile(path, []byte(`{"version": 9}`), 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := LoadAgreedTransfer("new-format"); got != nil || err != nil {
		t.Errorf("record of a newer version = %+v, %v", got, err)
	}
	if err := SaveAgreedTransfer(agreedExample("tx-2")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"tx-1": true, "tx-2": true, "new-format": true, "tx-old": false, "ancient": false} {
		if _, err := os.Stat(filepath.Join(dir.AgreedDir(), name+".json")); (err == nil) != want {
			t.Errorf("%s.json exists = %v, want %v", name, err == nil, want)
		}
	}

	for i := 0; i < 2; i++ { // deleting twice is fine
		if err := DeleteAgreedTransfer("tx-1"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := LoadAgreedTransfer("tx-1"); got != nil {
		t.Error("the record is still there after it was deleted")
	}
}

// The optional facts about the probe are kept when they are there, and a record
// without them has none.
func TestAgreedTransferKeepsTheProbe(t *testing.T) {
	t.Setenv(ConfigDirEnv, t.TempDir())
	for id, api := range map[string]AgreedAPI{
		"full": {URL: "https://api.example.com/", Method: "POST", Network: "solana", IdempotencyKey: "k", MaxTimeoutSeconds: 120, HadHeaders: true, HadBody: true},
		"old":  {URL: "https://api.example.com/", Method: "GET", Network: "solana"},
	} {
		record := agreedExample(id)
		record.Kind, record.X402 = AgreedX402, &api
		if err := SaveAgreedTransfer(record); err != nil {
			t.Fatal(err)
		}
		if got, err := LoadAgreedTransfer(id); err != nil || got == nil || *got.X402 != api {
			t.Errorf("%s = %+v, %v", id, got, err)
		}
	}
	dir, _ := ResolveConfigDir()
	data, err := os.ReadFile(filepath.Join(dir.AgreedDir(), "old.json"))
	if err != nil || strings.Contains(string(data), "had_") || strings.Contains(string(data), "max_timeout") {
		t.Errorf("record without these facts = %s, %v", data, err)
	}
}

// An id becomes a file name, so one that is a path is never used.
func TestAgreedTransferRefusesPathIDs(t *testing.T) {
	home := t.TempDir()
	t.Setenv(ConfigDirEnv, home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "../config", `..\config`, "a/b", "a.b", "-x", "C:x"} {
		if err := SaveAgreedTransfer(agreedExample(id)); err == nil {
			t.Errorf("a record was saved as %q", id)
		}
		if got, err := LoadAgreedTransfer(id); got != nil || err != nil {
			t.Errorf("load %q = %v, %v", id, got, err)
		}
		if err := DeleteAgreedTransfer(id); err != nil {
			t.Errorf("delete %q: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config.json")); err != nil {
		t.Error("config.json is gone")
	}
}
