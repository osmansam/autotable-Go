//go:build integration

package planusage

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestMeasureMongoCountsOnlyThisWorkspace(t *testing.T) {
	f := testmongo.New(t)
	now := time.Date(2027, 1, 31, 23, 30, 0, 0, time.UTC)
	limits := models.PlanLimits{Projects: 3, Builders: 1, Records: 20, WebsiteAI: 25}
	tenant, other := primitive.NewObjectID(), primitive.NewObjectID()
	insert := func(collection string, docs ...interface{}) {
		t.Helper()
		if _, err := f.DB.Collection(collection).InsertMany(f.Ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(projects, builders, records, ai int64) {
		t.Helper()
		got, err := Measure(f.Ctx, f.DB, tenant, limits, now)
		want := []Item{{"projects", projects, 3}, {"builders", builders, 1}, {"records", records, 20}, {"websiteAi", ai, 25}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v %v, want %+v", got, err, want)
		}
	}
	expect(0, 0, 0, 0)

	live, paused, foreign := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	insert("projects", models.Project{ID: live, TenantID: tenant, Slug: "a", IsActive: true}, models.Project{ID: paused, TenantID: tenant, Slug: "b"}, models.Project{ID: foreign, TenantID: other, Slug: "c", IsActive: true})
	for _, p := range []struct{ tenant, project primitive.ObjectID }{{tenant, live}, {tenant, paused}, {other, foreign}} {
		prefix := "tenant_" + p.tenant.Hex() + "_project_" + p.project.Hex() + "_"
		insert(prefix+"containers", bson.M{"schemaName": "orders"}, bson.M{"schemaName": "empty"}, bson.M{"schemaName": "role"},
			bson.M{"schemaName": "auth", "isAuthContainer": true}, bson.M{"schemaName": "staff", "isAuthContainer": true})
		insert(prefix+"orders", bson.M{}, bson.M{}, bson.M{})
		for _, free := range []string{"role", "auth", "staff", "pages", "audit_logs"} {
			insert(prefix+free, bson.M{}, bson.M{})
		}
	}

	owner, developer, viewer, disabled, outsider := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	member := func(in, user primitive.ObjectID, role string, status models.MembershipStatus) interface{} {
		return models.TenantMembership{ID: primitive.NewObjectID(), TenantID: in, UserID: user, Roles: []string{role}, Status: status}
	}
	works := func(in, project, user primitive.ObjectID, role string, status models.MembershipStatus) interface{} {
		return models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: in, ProjectID: project, UserID: user, Roles: []string{role}, Status: status}
	}
	active, off := models.MembershipStatusActive, models.MembershipStatusDisabled
	insert("tenant_memberships", member(tenant, owner, models.TenantRoleOwner, active), member(tenant, developer, models.TenantRoleMember, active),
		member(tenant, viewer, models.TenantRoleMember, active), member(tenant, disabled, models.TenantRoleMember, off), member(other, outsider, models.TenantRoleOwner, active))
	insert("project_memberships", works(tenant, live, owner, models.ProjectRoleAdmin, active), works(tenant, live, developer, models.ProjectRoleDeveloper, active),
		works(tenant, paused, developer, models.ProjectRoleEditor, active), works(tenant, live, viewer, models.ProjectRoleViewer, active),
		works(tenant, paused, viewer, models.ProjectRoleEditor, off), works(tenant, live, disabled, models.ProjectRoleAdmin, active),
		works(other, foreign, outsider, models.ProjectRoleAdmin, active))

	var wait sync.WaitGroup
	for range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if err := CountWebsiteAI(f.Ctx, f.DB, tenant, now); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	if err := CountWebsiteAI(f.Ctx, f.DB, other, now); err != nil {
		t.Fatal(err)
	}
	expect(2, 2, 6, 20)
	now = now.Add(time.Hour)
	expect(2, 2, 6, 0)
}

func TestNextMonth(t *testing.T) {
	if got := NextMonth(time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("", -6*3600))); !got.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
}
