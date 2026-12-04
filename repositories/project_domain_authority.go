package repositories

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
	"golang.org/x/net/idna"
	"strings"
	"sync/atomic"
	"time"
)

var ErrDomainAuthority = errors.New("native domain authority is not available for this operation")
var configuredDomainAuthority atomic.Pointer[ProjectDomainRepository]

func ConfigureDomainAuthorityRepository(r *ProjectDomainRepository) {
	configuredDomainAuthority.Store(r)
}
func ConfiguredDomainAuthorityRepository() *ProjectDomainRepository {
	return configuredDomainAuthority.Load()
}
func (r *ProjectDomainRepository) CheckLegacyDomainAdmission(ctx context.Context, in models.DomainLegacyDispatch) error {
	rows, err := r.LegacyAuthorities(ctx, in)
	if err != nil {
		return err
	}
	if len(rows) > 1 {
		return ErrDomainAuthority
	}
	if len(rows) == 0 && in.AmbiguousProviderScope {
		n, err := r.db.Collection("project_domain_authorities").CountDocuments(ctx, bson.M{"providerTargetKey": bson.M{"$regex": "^vercel:"}}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if n != 0 {
			return ErrDomainAuthority
		}
	}
	for _, row := range rows {
		if row.Mode != "staged" {
			return ErrDomainAuthority
		}
	}
	return nil
}

// Authority transitions and dispatch admissions contend on the same document.
// This fences admission only; a committed older dispatch still needs settlement.
func DomainAuthorityTransaction(ctx context.Context, db *mongo.Database, fn func(mongo.SessionContext) error) error {
	session, err := db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(sc mongo.SessionContext) (interface{}, error) { return nil, fn(sc) }, options.Transaction().SetReadConcern(readconcern.Snapshot()).SetWriteConcern(writeconcern.Majority()).SetReadPreference(readpref.Primary()))
	return err
}
func (r *ProjectDomainRepository) Authority(ctx context.Context, targetID string) (models.DomainAuthority, error) {
	var a models.DomainAuthority
	err := r.db.Collection("project_domain_authorities", options.Collection().SetReadPreference(readpref.Primary()).SetReadConcern(readconcern.Majority())).FindOne(ctx, bson.M{"_id": targetID}).Decode(&a)
	return a, err
}
func (r *ProjectDomainRepository) LockDomainAuthority(ctx context.Context, targetID, binding string, modes ...string) (models.DomainAuthority, error) {
	f := bson.M{"_id": targetID, "mode": bson.M{"$in": modes}, "bindingHash": bson.M{"$type": "string", "$ne": ""}}
	if binding != "" {
		f["bindingHash"] = binding
	}
	var a models.DomainAuthority
	err := r.db.Collection("project_domain_authorities").FindOneAndUpdate(ctx, f, bson.M{"$inc": bson.M{"revision": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = ErrDomainAuthority
	}
	return a, err
}
func (r *ProjectDomainRepository) CheckDomainTarget(ctx context.Context, target models.DomainDeploymentTarget, modes ...string) error {
	a, err := r.Authority(ctx, target.ID)
	if err != nil {
		return ErrDomainAuthority
	}
	if a.BindingHash != models.DomainTargetBinding(target) {
		return ErrDomainAuthority
	}
	for _, mode := range modes {
		if a.Mode == mode {
			return nil
		}
	}
	return ErrDomainAuthority
}
func legacySourceMatch(t, p, schema primitive.ObjectID, name string) bson.M {
	f := bson.M{"tenantId": t, "projectId": p}
	if !schema.IsZero() {
		f["schemaId"] = schema
	} else {
		f["schemaNames"] = name
	}
	return bson.M{"sources": bson.M{"$elemMatch": f}}
}
func (r *ProjectDomainRepository) LegacyAuthorities(ctx context.Context, in models.DomainLegacyDispatch) ([]models.DomainAuthority, error) {
	filters := bson.A{}
	if in.ProviderProjectID != "" {
		filters = append(filters, bson.M{"providerTargetKey": "vercel:" + in.ProviderProjectID})
	}
	if in.ProviderDomainRequest && in.Hostname != "" {
		host, err := idna.Lookup.ToASCII(strings.ToLower(strings.TrimSuffix(in.Hostname, ".")))
		if err != nil {
			return nil, ErrDomainAuthority
		}
		var claim struct {
			TargetID string `bson:"deploymentTargetId"`
		}
		err = r.db.Collection("project_domains").FindOne(ctx, bson.M{"hostname": host}).Decode(&claim)
		if err == nil {
			filters = append(filters, bson.M{"_id": claim.TargetID})
		} else if !errors.Is(err, mongo.ErrNoDocuments) {
			return nil, err
		}
	}
	if !in.TenantID.IsZero() && !in.ProjectID.IsZero() && (!in.SchemaID.IsZero() || in.SchemaName != "") {
		filters = append(filters, legacySourceMatch(in.TenantID, in.ProjectID, in.SchemaID, in.SchemaName))
	}
	if !in.CredentialID.IsZero() {
		filters = append(filters, bson.M{"credentialIds": in.CredentialID})
	}
	if len(filters) == 0 {
		return nil, nil
	}
	cur, err := r.db.Collection("project_domain_authorities").Find(ctx, bson.M{"$or": filters}, options.Find().SetLimit(2))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var result []models.DomainAuthority
	err = cur.All(ctx, &result)
	return result, err
}
func (r *ProjectDomainRepository) CheckLegacyDomainWrite(ctx context.Context, in models.DomainLegacyDispatch) error {
	rows, err := r.LegacyAuthorities(ctx, in)
	if err != nil {
		return err
	}
	for _, a := range rows {
		if _, err = r.LockDomainAuthority(ctx, a.ID, a.BindingHash, "staged"); err != nil {
			return err
		}
	}
	return nil
}
func (r *ProjectDomainRepository) BeginLegacyDomainOperation(ctx context.Context, in models.DomainLegacyDispatch) (*models.DomainLegacyOperation, error) {
	if err := r.CheckLegacyDomainAdmission(ctx, in); err != nil {
		return nil, err
	}
	rows, err := r.LegacyAuthorities(ctx, in)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, ErrDomainAuthority
	}
	var op *models.DomainLegacyOperation
	err = DomainAuthorityTransaction(ctx, r.db, func(sc mongo.SessionContext) error {
		a, e := r.LockDomainAuthority(sc, rows[0].ID, rows[0].BindingHash, "staged")
		if e != nil {
			return e
		}
		if in.Method == "GET" || in.Method == "HEAD" || in.Method == "OPTIONS" {
			return nil
		}
		op = &models.DomainLegacyOperation{ID: primitive.NewObjectID(), TargetID: a.ID, Generation: a.Generation, TenantID: in.TenantID, ProjectID: in.ProjectID, SchemaID: in.SchemaID, CredentialID: in.CredentialID, OutboxEventID: in.OutboxEventID, Hostname: in.Hostname, Method: strings.ToUpper(in.Method), Outcome: "dispatched", DispatchedAt: time.Now().UTC()}
		_, e = r.db.Collection("project_domain_legacy_operations").InsertOne(sc, op)
		return e
	})
	return op, err
}
func (r *ProjectDomainRepository) AcknowledgeLegacyDomainOperation(ctx context.Context, op models.DomainLegacyOperation, outcome string) error {
	if outcome != "acknowledged" && outcome != "rejected" && outcome != "ambiguous" {
		return ErrDomainBusy
	}
	_, err := r.db.Collection("project_domain_legacy_operations", options.Collection().SetWriteConcern(writeconcern.Majority())).UpdateOne(ctx, bson.M{"_id": op.ID, "targetId": op.TargetID, "generation": op.Generation, "outcome": "dispatched"}, bson.M{"$set": bson.M{"outcome": outcome, "settledAt": time.Now().UTC()}})
	return err
}
func (r *ProjectDomainRepository) PendingLegacyDomainOperations(ctx context.Context, targetID string) (int64, error) {
	return r.db.Collection("project_domain_legacy_operations").CountDocuments(ctx, bson.M{"targetId": targetID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}})
}

// Only explicit infrastructure bindings are retired. A business container named
// domains in another project or with a different stable ID remains a template.
func (r *ProjectDomainRepository) FilterDomainTemplateContainers(ctx context.Context, tenant, project primitive.ObjectID, containers []models.ContainerModel) ([]models.ContainerModel, error) {
	result := make([]models.ContainerModel, 0, len(containers))
	for _, c := range containers {
		rows, err := r.LegacyAuthorities(ctx, models.DomainLegacyDispatch{TenantID: tenant, ProjectID: project, SchemaID: c.ID, SchemaName: c.SchemaName})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			result = append(result, c)
		}
	}
	return result, nil
}
func (r *ProjectDomainRepository) LiveLegacySchemaID(ctx context.Context, t, p primitive.ObjectID, schema string) (primitive.ObjectID, error) {
	var c models.ContainerModel
	err := r.db.Collection(utils.GetProjectCollectionName(t.Hex(), p.Hex(), "containers")).FindOne(ctx, bson.M{"schemaName": schema}, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&c)
	return c.ID, err
}
