package domainmigration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"net/url"
	"sort"
	"strings"
)

type MigrationInput struct {
	Target        models.DomainDeploymentTarget `json:"target"`
	Sources       []models.DomainLegacySource   `json:"sources"`
	CredentialIDs []primitive.ObjectID          `json:"credentialIds"`
	Operator      string                        `json:"operator"`
	Reason        string                        `json:"reason"`
}
type MigrationDomain struct {
	TenantID     primitive.ObjectID `json:"tenantId"`
	ProjectID    primitive.ObjectID `json:"projectId"`
	SchemaID     primitive.ObjectID `json:"schemaId"`
	RecordID     primitive.ObjectID `json:"recordId"`
	Hostname     string             `json:"hostname"`
	IsPrimary    bool               `json:"isPrimary"`
	LegacyStatus string             `json:"legacyStatus"`
}
type MigrationReport struct {
	Input            MigrationInput         `json:"input"`
	Hash             string                 `json:"hash"`
	SourceHash       string                 `json:"sourceHash"`
	Conflicts        []string               `json:"conflicts"`
	Domains          []MigrationDomain      `json:"domains"`
	CredentialImpact CredentialImpactReport `json:"credentialImpact"`
}
type CredentialImpactRow struct {
	ID         primitive.ObjectID   `json:"credentialId"`
	Name       string               `json:"name"`
	ProjectIDs []primitive.ObjectID `json:"projectIds"`
	Usages     []string             `json:"usages"`
}
type CredentialImpactReport struct {
	CoreHash    string                `json:"-"`
	Hash        string                `json:"hash"`
	Credentials []CredentialImpactRow `json:"credentials"`
}
type legacyRow struct {
	ID         primitive.ObjectID `bson:"_id"`
	Hostname   string             `bson:"hostname"`
	ProjectKey string             `bson:"projectKey"`
	Type       string             `bson:"type"`
	Status     string             `bson:"status"`
	IsPrimary  bool               `bson:"isPrimary"`
}

func digest(value interface{}) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func validOperator(operator, reason string) bool {
	return strings.TrimSpace(operator) != "" && strings.TrimSpace(reason) != "" && len(operator) <= 200 && len(reason) <= 2000
}
func allowedTenant(target models.DomainDeploymentTarget, tenant primitive.ObjectID) bool {
	if tenant.IsZero() {
		return false
	}
	if target.AllTenants {
		return true
	}
	for _, id := range target.TenantIDs {
		if id == tenant {
			return true
		}
	}
	return false
}
func activeScope(ctx context.Context, db *mongo.Database, tenant, project primitive.ObjectID) (models.Project, error) {
	var p models.Project
	if err := db.Collection("projects").FindOne(ctx, bson.M{"_id": project, "tenantId": tenant, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}).Decode(&p); err != nil {
		return p, repositories.ErrDomainNotFound
	}
	if err := db.Collection("tenants").FindOne(ctx, bson.M{"_id": tenant, "isActive": true}).Err(); err != nil {
		return p, repositories.ErrDomainNotFound
	}
	return p, nil
}
func validateTarget(t models.DomainDeploymentTarget) error {
	if t.ID == "" || t.Provider != "vercel" || !strings.HasPrefix(t.ProjectID, "prj_") || t.TokenEnv == "" || (!t.AllTenants && len(t.TenantIDs) == 0) || len(t.BaseDomains) == 0 {
		return fmt.Errorf("explicit Vercel target binding, secret reference, tenants and platform bases are required")
	}
	if t.AllTenants && len(t.TenantIDs) > 0 {
		return fmt.Errorf("shared targets must omit tenantIds")
	}
	for _, base := range t.BaseDomains {
		host, err := services.NormalizeDomainHostname(base, nil)
		if err != nil || host != base {
			return fmt.Errorf("invalid platform base")
		}
	}
	return nil
}
func sourceKey(s models.DomainLegacySource) string {
	return s.TenantID.Hex() + ":" + s.ProjectID.Hex() + ":" + s.SchemaID.Hex()
}
func recordKey(t, p, s, r primitive.ObjectID) string {
	return t.Hex() + ":" + p.Hex() + ":" + s.Hex() + ":" + r.Hex()
}
func readSources(ctx context.Context, db *mongo.Database, input MigrationInput) ([]models.DomainLegacySource, []MigrationDomain, string, []string, []primitive.ObjectID, error) {
	sources := make([]models.DomainLegacySource, 0, len(input.Sources))
	domains := []MigrationDomain{}
	conflicts := []string{}
	snapshots := []interface{}{}
	credentials := map[primitive.ObjectID]bool{}
	hosts := map[string]bool{}
	primary := map[primitive.ObjectID]int{}
	seenSources := map[string]bool{}
	for _, source := range input.Sources {
		key := sourceKey(source)
		if source.TenantID.IsZero() || source.ProjectID.IsZero() || source.SchemaID.IsZero() || !allowedTenant(input.Target, source.TenantID) || seenSources[key] {
			conflicts = append(conflicts, "invalid or duplicate source scope: "+key)
			continue
		}
		seenSources[key] = true
		p, err := activeScope(ctx, db, source.TenantID, source.ProjectID)
		if err != nil {
			conflicts = append(conflicts, "source project is not active: "+key)
			continue
		}
		var c models.ContainerModel
		if err = db.Collection(utils.GetProjectCollectionName(source.TenantID.Hex(), source.ProjectID.Hex(), "containers")).FindOne(ctx, bson.M{"_id": source.SchemaID}).Decode(&c); err != nil {
			return nil, nil, "", nil, nil, fmt.Errorf("source container is unavailable: %s", key)
		}
		if (c.TenantID != nil && *c.TenantID != source.TenantID) || (c.ProjectID != nil && *c.ProjectID != source.ProjectID) || c.SchemaName == "" {
			conflicts = append(conflicts, "source container ownership mismatch: "+key)
			continue
		}
		source.SchemaName = c.SchemaName
		names := map[string]bool{c.SchemaName: true}
		for _, name := range source.SchemaNames {
			if name != "" {
				names[name] = true
			}
		}
		source.SchemaNames = []string{}
		for name := range names {
			source.SchemaNames = append(source.SchemaNames, name)
		}
		sort.Strings(source.SchemaNames)
		sources = append(sources, source)
		for _, w := range c.Workflows {
			visitSteps(w.Steps, func(step models.DynamicWorkflowStep) {
				if step.Type != "call_api" {
					return
				}
				raw, _ := step.Config["url"].(string)
				u, _ := url.Parse(raw)
				if u == nil || !strings.EqualFold(u.Hostname(), "api.vercel.com") {
					return
				}
				value, _ := step.Config["credentialId"].(string)
				if id, e := primitive.ObjectIDFromHex(value); e == nil {
					credentials[id] = true
				}
			})
		}
		cur, err := db.Collection(utils.GetProjectCollectionName(source.TenantID.Hex(), source.ProjectID.Hex(), c.SchemaName)).Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(10001))
		if err != nil {
			return nil, nil, "", nil, nil, err
		}
		var rows []legacyRow
		err = cur.All(ctx, &rows)
		_ = cur.Close(ctx)
		if err != nil {
			return nil, nil, "", nil, nil, err
		}
		if len(rows) > 10000 {
			return nil, nil, "", nil, nil, fmt.Errorf("source exceeds migration observation limit")
		}
		excluded := map[primitive.ObjectID]string{}
		exclusions, e := db.Collection("project_domain_migration_exclusions").Find(ctx, bson.M{"targetId": input.Target.ID, "tenantId": source.TenantID, "projectId": source.ProjectID, "schemaId": source.SchemaID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if e != nil {
			return nil, nil, "", nil, nil, e
		}
		var exclusionRows []bson.M
		e = exclusions.All(ctx, &exclusionRows)
		_ = exclusions.Close(ctx)
		if e != nil {
			return nil, nil, "", nil, nil, e
		}
		for _, exclusion := range exclusionRows {
			id, _ := exclusion["recordId"].(primitive.ObjectID)
			host, _ := exclusion["hostname"].(string)
			excluded[id] = host
		}
		snapshots = append(snapshots, []interface{}{sourceKey(source), c, rows, exclusionRows})
		for _, row := range rows {
			if row.Type == "platform-subdomain" {
				valid := false
				for _, base := range input.Target.BaseDomains {
					valid = valid || row.Hostname == p.Slug+"."+base
				}
				if valid {
					continue
				}
			}
			host, e := services.NormalizeDomainHostname(row.Hostname, input.Target.BaseDomains)
			if e != nil || row.ID.IsZero() {
				conflicts = append(conflicts, "malformed legacy hostname/record in "+key)
				continue
			}
			if row.ProjectKey != "" && row.ProjectKey != p.Slug {
				conflicts = append(conflicts, "legacy record project scope mismatch: "+row.ID.Hex())
				continue
			}
			if excluded[row.ID] == host {
				continue
			}
			if hosts[host] {
				conflicts = append(conflicts, "competing legacy hostname: "+host)
			}
			hosts[host] = true
			if row.IsPrimary {
				primary[source.ProjectID]++
				if primary[source.ProjectID] > 1 {
					conflicts = append(conflicts, "competing primary intent in project: "+source.ProjectID.Hex())
				}
			}
			domains = append(domains, MigrationDomain{TenantID: source.TenantID, ProjectID: source.ProjectID, SchemaID: source.SchemaID, RecordID: row.ID, Hostname: host, IsPrimary: row.IsPrimary, LegacyStatus: row.Status})
		}
	}
	ids := []primitive.ObjectID{}
	for id := range credentials {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Hex() < ids[j].Hex() })
	return sources, domains, digest(snapshots), conflicts, ids, nil
}
func visitSteps(steps []models.DynamicWorkflowStep, visit func(models.DynamicWorkflowStep)) {
	for _, s := range steps {
		visit(s)
		visitSteps(s.Steps, visit)
		visitSteps(s.ElseSteps, visit)
		for _, branch := range s.Branches {
			visitSteps(branch.Steps, visit)
		}
	}
}
func credentialImpact(ctx context.Context, db *mongo.Database, ids []primitive.ObjectID) (CredentialImpactReport, error) {
	report := CredentialImpactReport{Credentials: []CredentialImpactRow{}}
	state := []interface{}{}
	names, err := db.ListCollectionNames(ctx, bson.M{"$or": bson.A{bson.M{"name": "containers"}, bson.M{"name": bson.M{"$regex": "^tenant_.+_project_.+_containers$"}}}})
	if err != nil {
		return report, err
	}
	sort.Strings(names)
	for _, id := range ids {
		var c models.ExternalAPICredential
		if err = db.Collection("external_api_credentials").FindOne(ctx, bson.M{"_id": id}).Decode(&c); err != nil {
			return report, fmt.Errorf("reviewed provider credential is unavailable: %s", id.Hex())
		}
		row := CredentialImpactRow{ID: id, Name: c.Name, ProjectIDs: []primitive.ObjectID{}, Usages: []string{}}
		projects := map[primitive.ObjectID]bool{}
		if !c.ProjectID.IsZero() {
			projects[c.ProjectID] = true
		}
		cur, e := db.Collection("external_api_credential_grants").Find(ctx, bson.M{"credentialId": id}, options.Find().SetSort(bson.D{{Key: "projectId", Value: 1}}))
		if e != nil {
			return report, e
		}
		var grants []models.ExternalAPICredentialGrant
		e = cur.All(ctx, &grants)
		_ = cur.Close(ctx)
		if e != nil {
			return report, e
		}
		for _, g := range grants {
			projects[g.ProjectID] = true
		}
		for p := range projects {
			row.ProjectIDs = append(row.ProjectIDs, p)
		}
		sort.Slice(row.ProjectIDs, func(i, j int) bool { return row.ProjectIDs[i].Hex() < row.ProjectIDs[j].Hex() })
		for _, name := range names {
			cur, e := db.Collection(name).Find(ctx, bson.M{})
			if e != nil {
				return report, e
			}
			var containers []models.ContainerModel
			e = cur.All(ctx, &containers)
			_ = cur.Close(ctx)
			if e != nil {
				return report, e
			}
			for _, container := range containers {
				for _, w := range container.Workflows {
					visitSteps(w.Steps, func(s models.DynamicWorkflowStep) {
						credential, _ := s.Config["credentialId"].(string)
						if credential == id.Hex() {
							row.Usages = append(row.Usages, name+"/"+container.ID.Hex()+"/"+w.Name+"/"+s.Name)
						}
					})
				}
			}
		}
		sort.Strings(row.Usages)
		// Secret material never enters the report. Its digest only invalidates
		// a reviewed impact hash if a credential was replaced concurrently.
		state = append(state, credentialSecurityState(c, grants))
		report.Credentials = append(report.Credentials, row)
	}
	report.CoreHash = digest(state)
	report.Hash = digest([]interface{}{report.CoreHash, report.Credentials})
	return report, nil
}

func credentialSecurityState(c models.ExternalAPICredential, grants []models.ExternalAPICredentialGrant) interface{} {
	ids := []string{}
	for _, grant := range grants {
		ids = append(ids, grant.TenantID.Hex()+":"+grant.ProjectID.Hex())
	}
	sort.Strings(ids)
	hosts := append([]string{}, c.AllowedDomains...)
	sort.Strings(hosts)
	return []interface{}{c.ID, c.TenantID, c.ProjectID, c.EffectiveScope(), c.Name, c.AuthType, c.HeaderName, hosts, c.ExpiresAt, c.RevokedAt, digest(c.EncryptedSecret), ids}
}
func credentialCore(ctx context.Context, db *mongo.Database, ids []primitive.ObjectID) (string, error) {
	state := []interface{}{}
	for _, id := range ids {
		var credential models.ExternalAPICredential
		if err := db.Collection("external_api_credentials").FindOne(ctx, bson.M{"_id": id}).Decode(&credential); err != nil {
			return "", err
		}
		cur, err := db.Collection("external_api_credential_grants").Find(ctx, bson.M{"credentialId": id})
		if err != nil {
			return "", err
		}
		var grants []models.ExternalAPICredentialGrant
		err = cur.All(ctx, &grants)
		_ = cur.Close(ctx)
		if err != nil {
			return "", err
		}
		state = append(state, credentialSecurityState(credential, grants))
	}
	return digest(state), nil
}
func CredentialImpact(ctx context.Context, db *mongo.Database, targetID string) (CredentialImpactReport, error) {
	a, err := repositories.NewProjectDomainRepository(db).Authority(ctx, targetID)
	if err != nil {
		return CredentialImpactReport{}, err
	}
	return credentialImpact(ctx, db, a.CredentialIDs)
}
func Preflight(ctx context.Context, db *mongo.Database, input MigrationInput) (MigrationReport, error) {
	report := MigrationReport{Input: input, Conflicts: []string{}, Domains: []MigrationDomain{}}
	if !validOperator(input.Operator, input.Reason) {
		return report, fmt.Errorf("operator identity and audit reason are required")
	}
	if err := validateTarget(input.Target); err != nil {
		return report, err
	}
	sources, domains, hash, conflicts, providerCredentials, err := readSources(ctx, db, input)
	if err != nil {
		return report, err
	}
	report.Input.Sources, report.Domains, report.SourceHash, report.Conflicts = sources, domains, hash, conflicts
	unbound, err := unboundProviderSources(ctx, db, report.Input)
	if err != nil {
		return report, err
	}
	report.Conflicts = append(report.Conflicts, unbound...)
	seen := map[primitive.ObjectID]bool{}
	ids := []primitive.ObjectID{}
	for _, id := range input.CredentialIDs {
		if id.IsZero() || seen[id] {
			report.Conflicts = append(report.Conflicts, "invalid or duplicate provider credential ID")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, id := range providerCredentials {
		if !seen[id] {
			report.Conflicts = append(report.Conflicts, "provider workflow credential must be included in retirement impact: "+id.Hex())
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Hex() < ids[j].Hex() })
	report.Input.CredentialIDs = ids
	report.CredentialImpact, err = credentialImpact(ctx, db, ids)
	if err != nil {
		return report, err
	}
	r := repositories.NewProjectDomainRepository(db)
	if a, e := r.Authority(ctx, input.Target.ID); e == nil {
		if a.BindingHash != models.DomainTargetBinding(input.Target) || a.Mode != "staged" {
			report.Conflicts = append(report.Conflicts, "target already has a different binding or has passed staging")
		}
	} else if !errors.Is(e, mongo.ErrNoDocuments) {
		return report, e
	}
	projectCounts := map[models.DomainScope]int64{}
	ceilingReported := map[models.DomainScope]bool{}
	for _, d := range domains {
		scope := models.DomainScope{TenantID: d.TenantID, ProjectID: d.ProjectID}
		if _, seen := projectCounts[scope]; !seen {
			count, e := db.Collection("project_domains").CountDocuments(ctx, bson.M{"tenantId": scope.TenantID, "projectId": scope.ProjectID})
			if e != nil {
				return report, e
			}
			projectCounts[scope] = count
		}
		var held models.ProjectDomain
		e := db.Collection("project_domains").FindOne(ctx, bson.M{"hostname": d.Hostname}).Decode(&held)
		if e == nil && (!held.Imported || held.DeploymentTargetID != input.Target.ID || held.TenantID != d.TenantID || held.ProjectID != d.ProjectID || held.MigrationSourceID != d.SchemaID || held.MigrationRecordID != d.RecordID) {
			report.Conflicts = append(report.Conflicts, "hostname is already reserved: "+d.Hostname)
		} else if e != nil && !errors.Is(e, mongo.ErrNoDocuments) {
			return report, e
		}
		if errors.Is(e, mongo.ErrNoDocuments) {
			projectCounts[scope]++
		}
		if projectCounts[scope] > models.MaxProjectDomainAliases && !ceilingReported[scope] {
			report.Conflicts = append(report.Conflicts, "project exceeds supported routing cardinality: "+scope.ProjectID.Hex())
			ceilingReported[scope] = true
		}
		rows, e := r.LegacyAuthorities(ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: d.ProjectID, SchemaID: d.SchemaID})
		if e != nil {
			return report, e
		}
		for _, a := range rows {
			if a.ID != input.Target.ID {
				report.Conflicts = append(report.Conflicts, "source already belongs to another target")
			}
		}
	}
	for _, id := range ids {
		rows, e := r.LegacyAuthorities(ctx, models.DomainLegacyDispatch{CredentialID: id})
		if e != nil {
			return report, e
		}
		for _, a := range rows {
			if a.ID != input.Target.ID {
				report.Conflicts = append(report.Conflicts, "provider credential already belongs to another authority; separate it before migration")
			}
		}
	}

	report.Hash = digest([]interface{}{report.Input, report.SourceHash, report.Domains, report.CredentialImpact.Hash})
	return report, nil
}
