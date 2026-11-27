package main

import (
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
