//go:build integration

package main

import (
	"bytes"
	"context"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"net/http"
	"reflect"
	"sort"
	"testing"
)

type forbiddenProviderTransport struct{ t *testing.T }

func (r forbiddenProviderTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.t.Error("dry-run command contacted a provider")
	return nil, context.Canceled
}
func TestDomainCLIDryRunNeverWritesOrContactsProvider(t *testing.T) {
	f := testmongo.New(t)
	_, err := f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, models.DomainAuthority{ID: "website", BindingHash: "fixture", Mode: "fenced", Generation: 2})
	if err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	http.DefaultTransport = forbiddenProviderTransport{t}
	t.Cleanup(func() { http.DefaultTransport = original })
	before, err := f.DB.ListCollectionNames(f.Ctx, bson.M{})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(before)
	for _, command := range []string{"fence", "reconcile", "cutover", "recovery-challenge", "recover", "resolve-terminal", "resume", "renew-challenge", "exclude-import"} {
		var output bytes.Buffer
		if err = execute(f.Ctx, f.DB, commandOptions{Command: command, TargetID: "website"}, &output); err != nil {
			t.Fatalf("dry run %s: %v", command, err)
		}
		if !bytes.Contains(output.Bytes(), []byte(`"dryRun":true`)) {
			t.Fatalf("dry run %s not identified", command)
		}
	}
	after, err := f.DB.ListCollectionNames(f.Ctx, bson.M{})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(after)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("dry run created collections: before=%v after=%v", before, after)
	}
	var authority models.DomainAuthority
	_ = f.DB.Collection("project_domain_authorities").FindOne(f.Ctx, bson.M{"_id": "website"}).Decode(&authority)
	if authority.Mode != "fenced" || authority.Generation != 2 || authority.Revision != 0 {
		t.Fatal("dry run changed authority")
	}
}
