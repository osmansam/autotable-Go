//go:build integration

package services

import (
	"github.com/osmansam/autotableGo/internal/websitestarter"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestWebsiteStarterSectionReorderingUsesRealTransaction(t *testing.T) {
	f := newWorkflowMongoFixture(t)
	project := models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), Slug: "store", Name: "Website"}
	b, err := websitestarter.Build(project)
	if err != nil {
		t.Fatal(err)
	}
	meta := f.db.Collection(utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), "containers"))
	var pageSchema models.ContainerModel
	for _, c := range b.Containers {
		if _, err = meta.InsertOne(f.ctx, c); err != nil {
			t.Fatal(err)
		}
		if c.SchemaName == "sitePages" {
			pageSchema = c
		}
	}
	first := bson.M{"id": "section-one", "kind": "visual", "visualBlockId": "website-home-hero", "enabled": true}
	second := bson.M{"id": "section-two", "kind": "visual", "visualBlockId": "website-home-hero", "enabled": true}
	page := b.Records["sitePages"][0]
	page["blocks"] = bson.A{first, second}
	col := f.db.Collection(utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), "sitePages"))
	inserted, err := col.InsertOne(f.ctx, page)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.service.ExecuteWorkflow(f.ctx, ExecuteWorkflowInput{AccessIdentityInput: AccessIdentityInput{IdentityKind: AccessIdentityCaller, UserID: f.user.Hex(), UserRole: "admin", UserRoles: []string{"admin"}}, TenantID: project.TenantID.Hex(), ProjectID: project.ID.Hex(), Schema: "sitePages", WorkflowName: "reorderPageBlocks", Container: &pageSchema, Record: map[string]interface{}{"pageId": inserted.InsertedID.(primitive.ObjectID).Hex(), "version": 1, "nextVersion": 2, "blocks": []interface{}{second, first}, "updatedAt": "2026-12-22T20:00:00Z"}})
	if err != nil {
		t.Fatalf("new website cannot reorder sections: %v", err)
	}
	var saved bson.M
	if err = col.FindOne(f.ctx, bson.M{"_id": inserted.InsertedID}).Decode(&saved); err != nil {
		t.Fatal(err)
	}
	if saved["blocks"].(bson.A)[0].(bson.M)["id"] != "section-two" {
		t.Fatal("section order not persisted")
	}
}
