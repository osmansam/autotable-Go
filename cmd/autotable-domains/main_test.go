package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDomainCLIRequiresExplicitDatabaseAndReviewedApply(t *testing.T) {
	for _, args := range [][]string{{}, {"unknown"}, {"cutover", "--apply"}, {"cutover", "--uri-env", "TEST_URI", "--database", "test", "--target-id", "website", "--apply"}, {"resume", "--uri-env", "TEST_URI", "--database", "test", "--target-id", "website", "--operator", "operator", "--reason", "Resume exact claim", "--apply"}} {
		if _, err := parseOptions(args); err == nil {
			t.Fatalf("unsafe/incomplete CLI arguments accepted: %v", args)
		}
	}
}
func TestDomainCLIDefaultsToDryRunForEveryMutationCommand(t *testing.T) {
	for _, command := range []string{"stage", "fence", "cutover", "reconcile", "recover", "recovery-challenge", "resolve-terminal", "resume", "renew-challenge", "exclude-import"} {
		opts, err := parseOptions([]string{command, "--uri-env", "TEST_URI", "--database", "test", "--target-id", "website"})
		if err != nil || opts.Apply {
			t.Fatalf("dry-run default %s: %+v %v", command, opts, err)
		}
	}
}

func TestDomainCLIReadsBoundedReportsAtSupportedAliasCardinality(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	raw := []byte(`{"payload":"` + strings.Repeat("x", 3<<20) + `"}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Payload string `json:"payload"`
	}
	if err := readJSON(path, &report); err != nil || len(report.Payload) != 3<<20 {
		t.Fatalf("bounded valid report rejected: %d %v", len(report.Payload), err)
	}
	if err := os.WriteFile(path, []byte(`{"payload":"`+strings.Repeat("x", 17<<20)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := readJSON(path, &report); err == nil {
		t.Fatal("unbounded report accepted")
	}
}

func TestDomainCLIStatusAcceptsBoundedPaginationAndHistory(t *testing.T) {
	options, err := parseOptions([]string{"status", "--uri-env", "LOCAL_FIXTURE_URI", "--database", "fixture", "--target-id", "website", "--page", "2", "--limit", "50", "--include-history"})
	if err != nil || options.Page != 2 || options.Limit != 50 || !options.IncludeHistory || options.Apply {
		t.Fatalf("status pagination unavailable: %+v %v", options, err)
	}
}
