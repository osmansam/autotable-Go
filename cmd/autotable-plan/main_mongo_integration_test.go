//go:build integration

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestPlanMongoPreviewsThenSavesOneWorkspace(t *testing.T) {
	f := testmongo.New(t)
	for _, slug := range []string{"acme", "other"} {
		if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: primitive.NewObjectID(), Slug: slug, IsActive: true}); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(slug string) string {
		var tenant models.Tenant
		if err := f.DB.Collection("tenants").FindOne(f.Ctx, bson.M{"slug": slug}).Decode(&tenant); err != nil {
			t.Fatal(err)
		}
		return tenant.Plan
	}
	var out bytes.Buffer
	if err := changePlan(f.Ctx, f.DB, "acme", "pro", false, &out); err != nil || plan("acme") != "" || !strings.Contains(out.String(), "Starter -> Pro (preview") {
		t.Fatalf("preview: %v %q %s", err, plan("acme"), out.String())
	}
	if err := changePlan(f.Ctx, f.DB, "acme", "pro", true, &out); err != nil || plan("acme") != "pro" || plan("other") != "" {
		t.Fatalf("apply: %v %q %q", err, plan("acme"), plan("other"))
	}
	out.Reset()
	if err := listPlans(f.Ctx, f.DB, &out); err != nil || out.String() != "acme\tPro\t\nother\tStarter\t\n" {
		t.Fatalf("list: %v %q", err, out.String())
	}
	if err := changePlan(f.Ctx, f.DB, "missing", "pro", true, &out); err == nil {
		t.Fatal("missing workspace accepted")
	}
}
