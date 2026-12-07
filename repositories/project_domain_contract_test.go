package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// These tests exercise the actual driver encoder and transaction API with a
// controlled wire server. They intentionally require no MongoDB or provider.
func domainContractDocument(t testing.TB, value interface{}) bson.D {
	t.Helper()
	data, err := bson.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var d bson.D
	if err = bson.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return d
}
func domainContractCursor(mt *mtest.T, coll string, values ...interface{}) bson.D {
	docs := make([]bson.D, len(values))
	for i, v := range values {
		docs[i] = domainContractDocument(mt, v)
	}
	return mtest.CreateCursorResponse(0, mt.DB.Name()+"."+coll, mtest.FirstBatch, docs...)
}
func domainContractCount(mt *mtest.T, n int64) bson.D {
	return domainContractCursor(mt, "count", bson.M{"n": n})
}
func domainContractWrite(n int32) bson.D {
	return mtest.CreateSuccessResponse(bson.E{Key: "n", Value: n}, bson.E{Key: "nModified", Value: n})
}
func domainContractValue(mt *mtest.T, value interface{}) bson.D {
	return mtest.CreateSuccessResponse(bson.E{Key: "value", Value: domainContractDocument(mt, value)})
}
func domainContractCommands(mt *mtest.T, name, coll string) []*event.CommandStartedEvent {
	var found []*event.CommandStartedEvent
	for _, e := range mt.GetAllStartedEvents() {
		if e.CommandName == name && (coll == "" || e.Command.Lookup(name).StringValue() == coll) {
			found = append(found, e)
		}
	}
	return found
}
func domainContractCommand(mt *mtest.T, name, coll string, index int) bson.Raw {
	mt.Helper()
	found := domainContractCommands(mt, name, coll)
	if len(found) <= index {
		mt.Fatalf("missing %s %s #%d; saw %v", name, coll, index, mt.GetAllStartedEvents())
	}
	return found[index].Command
}
func domainContractEqual(mt *mtest.T, raw bson.Raw, want interface{}) {
	mt.Helper()
	var gotMap, wantMap bson.M
	if err := bson.Unmarshal(raw, &gotMap); err != nil {
		mt.Fatal(err)
	}
	data, err := bson.Marshal(want)
	if err != nil {
		mt.Fatal(err)
	}
	if err = bson.Unmarshal(data, &wantMap); err != nil {
		mt.Fatal(err)
	}
	if !reflect.DeepEqual(gotMap, wantMap) {
		mt.Fatalf("document = %#v; want %#v", gotMap, wantMap)
	}
}
func domainContractUpdate(mt *mtest.T, coll string, index int) bson.Raw {
	return domainContractCommand(mt, "update", coll, index).Lookup("updates").Array().Index(0).Value().Document()
}
func domainContractInsert(mt *mtest.T, coll string, index int) bson.Raw {
	return domainContractCommand(mt, "insert", coll, index).Lookup("documents").Array().Index(0).Value().Document()
}
func domainContractFixture() (models.DomainScope, models.ProjectDomain, models.DomainJob, time.Time) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := models.DomainScope{TenantID: primitive.NewObjectID(), ProjectID: primitive.NewObjectID()}
	d := models.ProjectDomain{ID: primitive.NewObjectID(), TenantID: s.TenantID, ProjectID: s.ProjectID, Hostname: "app.example.com", DeploymentTargetID: "target", Version: 3, Status: "pending", OperationState: "queued", ReservationExpiresAt: now.Add(time.Hour), AutoCheckDeadline: now.Add(time.Hour), DNSRecords: []models.DomainDNSRecord{}}
	j := models.DomainJob{ID: primitive.NewObjectID(), DomainID: d.ID, TenantID: s.TenantID, ProjectID: s.ProjectID, Version: d.Version, LeaseID: primitive.NewObjectID(), WorkerID: "worker", Status: "leased", LeaseUntil: now.Add(30 * time.Second), Kind: "check"}
	return s, d, j, now
}
func domainContractAuthority() models.DomainAuthority {
	return models.DomainAuthority{ID: "target", Mode: "native", BindingHash: "binding", Generation: 7}
}
func domainContractTransaction(mt *mtest.T, responses ...bson.D) {
	mt.AddMockResponses(domainContractWrite(1), domainContractWrite(1))
	mt.AddMockResponses(responses...)
	mt.AddMockResponses(mtest.CreateSuccessResponse())
}
func domainContractTransactionScope(mt *mtest.T, s models.DomainScope) {
	mt.Helper()
	guard := domainContractUpdate(mt, "project_domain_guards", 0)
	domainContractEqual(mt, guard.Lookup("q").Document(), bson.M{"_id": s.TenantID})
	lock := domainContractCommand(mt, "update", "project_domain_guards", 1)
	if !lock.Lookup("startTransaction").Boolean() || lock.Lookup("autocommit").Boolean() {
		mt.Fatal("mutation must start a transaction")
	}
	domainContractEqual(mt, lock.Lookup("readConcern").Document(), bson.M{"level": "snapshot"})
	commits := domainContractCommands(mt, "commitTransaction", "")
	if len(commits) != 1 {
		mt.Fatalf("commits=%d", len(commits))
	}
	domainContractEqual(mt, commits[0].Command.Lookup("writeConcern").Document(), bson.M{"w": "majority"})
}

func TestDomainContractScopedReads(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("get never drops tenant or project", func(mt *mtest.T) {
		s, d, _, _ := domainContractFixture()
		r := NewProjectDomainRepository(mt.DB)
		if r.Database() != mt.DB {
			mt.Fatal("wrong database")
		}
		mt.AddMockResponses(domainContractCursor(mt, "project_domains", d))
		got, err := r.Get(context.Background(), s, d.ID)
		if err != nil || got.ID != d.ID {
			mt.Fatalf("get=%+v %v", got, err)
		}
		domainContractEqual(mt, domainContractCommand(mt, "find", "project_domains", 0).Lookup("filter").Document(), bson.M{"_id": d.ID, "tenantId": s.TenantID, "projectId": s.ProjectID})
	})
	mt.Run("missing maps to domain error", func(mt *mtest.T) {
		s, d, _, _ := domainContractFixture()
		mt.AddMockResponses(domainContractCursor(mt, "project_domains"))
		got, err := NewProjectDomainRepository(mt.DB).Get(context.Background(), s, d.ID)
		if got != nil || !errors.Is(err, ErrDomainNotFound) {
			mt.Fatalf("get=%v %v", got, err)
		}
	})
	mt.Run("list bounds and primary requires active", func(mt *mtest.T) {
		s, d, _, _ := domainContractFixture()
		other := d
		other.ID = primitive.NewObjectID()
		other.Status = "active"
		mt.AddMockResponses(domainContractCount(mt, 2), domainContractCursor(mt, "project_domains", d, other), domainContractCursor(mt, "projects", bson.M{"_id": s.ProjectID, "primaryDomainId": d.ID}))
		page, err := NewProjectDomainRepository(mt.DB).List(context.Background(), s, -1, 200)
		if err != nil || page.Page != 1 || page.Limit != 100 || page.Total != 2 || len(page.Items) != 2 || page.Items[0].IsPrimary || page.Items[1].IsPrimary {
			mt.Fatalf("page=%+v %v", page, err)
		}
		cmd := domainContractCommand(mt, "find", "project_domains", 0)
		domainContractEqual(mt, cmd.Lookup("filter").Document(), domainFilter(s))
		domainContractEqual(mt, cmd.Lookup("sort").Document(), bson.M{"hostname": 1})
		if cmd.Lookup("limit").Int64() != 100 {
			mt.Fatal("unbounded list")
		}
		domainContractEqual(mt, domainContractCommand(mt, "find", "projects", 0).Lookup("filter").Document(), bson.M{"_id": s.ProjectID, "tenantId": s.TenantID})
	})
	mt.Run("active primary and pagination", func(mt *mtest.T) {
		s, d, _, _ := domainContractFixture()
		d.Status = "active"
		mt.AddMockResponses(domainContractCount(mt, 15), domainContractCursor(mt, "project_domains", d), domainContractCursor(mt, "projects", bson.M{"primaryDomainId": d.ID}))
		page, err := NewProjectDomainRepository(mt.DB).List(context.Background(), s, 3, 5)
		if err != nil || !page.Items[0].IsPrimary {
			mt.Fatalf("page=%+v %v", page, err)
		}
		cmd := domainContractCommand(mt, "find", "project_domains", 0)
		if cmd.Lookup("skip").Int64() != 10 || cmd.Lookup("limit").Int64() != 5 {
			mt.Fatal("incorrect page offset")
		}
	})
}

func TestDomainContractReservation(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("reservation guards quota and queues within a snapshot transaction", func(mt *mtest.T) {
		s, _, _, now := domainContractFixture()
		in := models.DomainReservationInput{Scope: s, Hostname: "app.example.com", TargetID: "target", TargetBinding: "binding", ActorID: primitive.NewObjectID(), Now: now.Add(1234567), Policy: models.DefaultDomainPolicy(), Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Value: "proof"}, RecoveryID: primitive.NewObjectID()}
		domainContractTransaction(mt, domainContractValue(mt, domainContractAuthority()), domainContractWrite(1), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
		d, err := NewProjectDomainRepository(mt.DB).Reserve(context.Background(), in)
		if err != nil {
			mt.Fatal(err)
		}
		if d.ID.IsZero() || d.Version != 1 || d.Status != "pending" || d.OperationState != "queued" || d.Challenge.Name != "_autotable-verification.app.example.com" || d.Challenge.Type != "TXT" || d.Challenge.Value != "proof" || d.RecoveryID != in.RecoveryID || !d.CreatedAt.Equal(in.Now.Truncate(time.Millisecond)) || !d.ReservationExpiresAt.Equal(d.CreatedAt.Add(in.Policy.ReservationLifetime)) {
			mt.Fatalf("reservation=%+v", d)
		}
		domainContractTransactionScope(mt, s)
		guard := domainContractUpdate(mt, "projects", 0)
		domainContractEqual(mt, guard.Lookup("q").Document(), bson.M{"_id": s.ProjectID, "tenantId": s.TenantID, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}})
		lock := domainContractCommand(mt, "findAndModify", "project_domain_authorities", 0)
		domainContractEqual(mt, lock.Lookup("query").Document(), bson.M{"_id": "target", "mode": bson.M{"$in": []string{"native"}}, "bindingHash": "binding"})
		job := domainContractInsert(mt, "project_domain_jobs", 0)
		if job.Lookup("domainId").ObjectID() != d.ID || job.Lookup("tenantId").ObjectID() != s.TenantID || job.Lookup("kind").StringValue() != "connect" {
			mt.Fatal("job lost ownership")
		}
		audit := domainContractInsert(mt, "project_domain_events", 0)
		if audit.Lookup("recoveryId").ObjectID() != in.RecoveryID || audit.Lookup("actorType").StringValue() != "management_user" {
			mt.Fatal("audit lost actor/recovery identity")
		}
		pipeline := domainContractCommand(mt, "aggregate", "project_domains", 2).Lookup("pipeline").Array().Index(0).Value().Document()
		domainContractEqual(mt, pipeline.Lookup("$match").Document(), bson.M{"tenantId": s.TenantID, "projectId": s.ProjectID})
	})
	mt.Run("invalid input issues no database commands", func(mt *mtest.T) {
		s, _, _, now := domainContractFixture()
		base := models.DomainReservationInput{Scope: s, Hostname: "app.example.com", TargetID: "target", ActorID: primitive.NewObjectID(), Now: now, Policy: models.DefaultDomainPolicy(), Challenge: models.DomainDNSRecord{Value: "proof"}}
		cases := []models.DomainReservationInput{}
		for i := 0; i < 7; i++ {
			in := base
			switch i {
			case 0:
				in.Hostname = ""
			case 1:
				in.Hostname = "UPPER.example.com"
			case 2:
				in.TargetID = ""
			case 3:
				in.ActorID = primitive.NilObjectID
			case 4:
				in.Now = time.Time{}
			case 5:
				in.Challenge.Value = ""
			case 6:
				in.Policy.ReservationLifetime = 0
			}
			cases = append(cases, in)
		}
		for _, in := range cases {
			got, err := NewProjectDomainRepository(mt.DB).Reserve(context.Background(), in)
			if got != nil || !errors.Is(err, ErrDomainBusy) {
				mt.Fatalf("invalid reserve=%v %v", got, err)
			}
		}
		if len(mt.GetAllStartedEvents()) != 0 {
			mt.Fatal("invalid input contacted database")
		}
	})
	mt.Run("duplicate hostname aborts without audit", func(mt *mtest.T) {
		s, _, _, now := domainContractFixture()
		in := models.DomainReservationInput{Scope: s, Hostname: "app.example.com", TargetID: "target", Operator: "operator", Now: now, Policy: models.DefaultDomainPolicy(), Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Value: "proof"}}
		domainContractTransaction(mt, domainContractValue(mt, domainContractAuthority()), domainContractWrite(1), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractWrite(1), mtest.CreateWriteErrorsResponse(mtest.WriteError{Index: 0, Code: 11000, Message: "duplicate"}))
		got, err := NewProjectDomainRepository(mt.DB).Reserve(context.Background(), in)
		if got != nil || !errors.Is(err, ErrDomainConflict) {
			mt.Fatalf("reserve=%v %v", got, err)
		}
		if len(domainContractCommands(mt, "abortTransaction", "")) != 1 || len(domainContractCommands(mt, "insert", "project_domain_jobs")) != 0 {
			mt.Fatal("duplicate must abort before dispatch")
		}
	})
}

func TestDomainContractMutations(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, kind := range []string{"primary", "verify", "remove", "remove_retry"} {
		kind := kind
		mt.Run(kind, func(mt *mtest.T) {
			s, d, _, now := domainContractFixture()
			in := models.DomainMutationInput{Scope: s, DomainID: d.ID, ExpectedVersion: d.Version, TargetBinding: "binding", ActorID: primitive.NewObjectID(), Now: now, Policy: models.DefaultDomainPolicy()}
			var responses []bson.D
			if kind == "primary" {
				d.Status = "active"
			}
			if kind == "remove_retry" {
				d.Status = "removing"
				d.OperationState = "failed"
				d.LastErrorCode = "old"
				d.LastErrorMessage = "old"
			}
			responses = append(responses, domainContractCursor(mt, "project_domains", d), domainContractValue(mt, domainContractAuthority()), domainContractWrite(1))
			switch kind {
			case "primary":
				responses = append(responses, domainContractWrite(1), domainContractWrite(1))
			case "verify":
				responses = append(responses, domainContractCount(mt, 0), domainContractCursor(mt, "project_domains", bson.M{}), domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			case "remove":
				responses = append(responses, domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			case "remove_retry":
				responses = append(responses, domainContractCount(mt, 0), domainContractCount(mt, 0), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			}
			domainContractTransaction(mt, responses...)
			r := NewProjectDomainRepository(mt.DB)
			var got *models.ProjectDomain
			var err error
			switch kind {
			case "primary":
				got, err = r.SetPrimary(context.Background(), in)
			case "verify":
				got, err = r.QueueVerification(context.Background(), in)
			default:
				got, err = r.BeginRemoval(context.Background(), in)
			}
			if err != nil || got == nil {
				mt.Fatalf("mutation=%+v %v", got, err)
			}
			domainContractTransactionScope(mt, s)
			domainContractEqual(mt, domainContractCommand(mt, "find", "project_domains", 0).Lookup("filter").Document(), domainFilterWithID(s, d.ID))
			if kind == "primary" {
				if !got.IsPrimary {
					mt.Fatal("primary not returned")
				}
				domainContractEqual(mt, domainContractUpdate(mt, "projects", 1).Lookup("u").Document(), bson.M{"$set": bson.M{"primaryDomainId": d.ID}})
			} else {
				job := domainContractInsert(mt, "project_domain_jobs", 0)
				if job.Lookup("domainId").ObjectID() != d.ID || job.Lookup("projectId").ObjectID() != s.ProjectID {
					mt.Fatal("job not scoped")
				}
				if kind == "verify" {
					if !domainContractUpdate(mt, "project_domain_jobs", 0).Lookup("u", "$set", "manual").Boolean() {
						mt.Fatal("manual check flag missing")
					}
				} else {
					if got.Status != "removing" || got.OperationState != "queued" || got.LastErrorCode != "" || got.NextAttemptAt == nil {
						mt.Fatalf("removal=%+v", got)
					}
					wantVersion := d.Version
					if kind == "remove" {
						wantVersion++
					}
					if got.Version != wantVersion {
						mt.Fatal("wrong desired generation")
					}
				}
			}
			audit := domainContractInsert(mt, "project_domain_events", 0)
			if audit.Lookup("actorId").ObjectID() != in.ActorID {
				mt.Fatal("audit identity missing")
			}
		})
	}
	for _, tc := range []struct {
		name          string
		status, state string
		version       int64
		want          error
	}{{"stale version", "pending", "queued", 99, ErrDomainVersion}, {"quarantine", "pending", "quarantined", 3, ErrDomainQuarantined}, {"reconciling", "pending", "reconciling", 3, ErrDomainQuarantined}, {"primary pending", "pending", "queued", 3, ErrDomainBusy}} {
		tc := tc
		mt.Run(tc.name, func(mt *mtest.T) {
			s, d, _, now := domainContractFixture()
			d.Status = tc.status
			d.OperationState = tc.state
			responses := []bson.D{domainContractCursor(mt, "project_domains", d), domainContractValue(mt, domainContractAuthority())}
			if tc.want == ErrDomainBusy {
				responses = append(responses, domainContractWrite(1))
			}
			domainContractTransaction(mt, responses...)
			got, err := NewProjectDomainRepository(mt.DB).SetPrimary(context.Background(), models.DomainMutationInput{Scope: s, DomainID: d.ID, ExpectedVersion: tc.version, Now: now})
			if got != nil || !errors.Is(err, tc.want) {
				mt.Fatalf("mutation=%v %v; want %v", got, err, tc.want)
			}
			if len(domainContractCommands(mt, "insert", "project_domain_events")) != 0 || len(domainContractCommands(mt, "commitTransaction", "")) != 0 {
				mt.Fatal("rejected mutation committed")
			}
		})
	}
	mt.Run("existing verification is idempotent", func(mt *mtest.T) {
		s, d, _, now := domainContractFixture()
		domainContractTransaction(mt, domainContractCursor(mt, "project_domains", d), domainContractValue(mt, domainContractAuthority()), domainContractWrite(1), domainContractCount(mt, 1))
		got, err := NewProjectDomainRepository(mt.DB).QueueVerification(context.Background(), models.DomainMutationInput{Scope: s, DomainID: d.ID, Now: now})
		if err != nil || got.ID != d.ID || len(domainContractCommands(mt, "insert", "project_domain_jobs")) != 0 {
			mt.Fatalf("idempotent check=%+v %v", got, err)
		}
	})
	mt.Run("manual cooldown gives remaining duration", func(mt *mtest.T) {
		s, d, _, now := domainContractFixture()
		last := now.Add(-20 * time.Second)
		domainContractTransaction(mt, domainContractCursor(mt, "project_domains", d), domainContractValue(mt, domainContractAuthority()), domainContractWrite(1), domainContractCount(mt, 0), domainContractCursor(mt, "project_domains", bson.M{"lastManualCheckAt": last}))
		_, err := NewProjectDomainRepository(mt.DB).QueueVerification(context.Background(), models.DomainMutationInput{Scope: s, DomainID: d.ID, Now: now, Policy: models.DefaultDomainPolicy()})
		var rate *DomainRateLimitError
		if !errors.As(err, &rate) || rate.RetryAfter != 40*time.Second || rate.Error() != "domain request limit exceeded" {
			mt.Fatalf("cooldown=%v", err)
		}
	})
}

func TestDomainContractCheckLifecycle(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, kind := range []string{"activate", "inactive project", "temporarily unavailable", "definite negative", "retry", "budget exhausted", "permanent failure", "expired proof"} {
		kind := kind
		mt.Run(kind, func(mt *mtest.T) {
			s, d, j, now := domainContractFixture()
			ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: now.Add(-time.Second)}
			d.Ownership = ready
			d.ProviderOwnership = ready
			d.DNS = ready
			d.TLS = ready
			d.Routing = ready
			in := models.DomainCheckResult{Job: j, Now: now, Ownership: ready, State: models.ProviderDomainState{Ownership: ready, DNS: ready, TLS: ready, Routing: ready, Attached: true, DNSRecords: []models.DomainDNSRecord{{Type: "CNAME", Name: d.Hostname, Value: "edge.example.net"}}}, Policy: models.DefaultDomainPolicy(), CountAutomatic: true}
			wantStatus := "active"
			wantState := "idle"
			switch kind {
			case "inactive project":
				wantStatus = "pending"
			case "temporarily unavailable":
				d.Status = "active"
				in.FailureCode = "provider_unavailable"
				in.State = models.ProviderDomainState{}
			case "definite negative":
				d.Status = "active"
				in.FailureCode = "provider_unavailable"
				in.State.DNS = models.DomainObservation{Status: models.DomainPending, CheckedAt: now}
				wantStatus = "pending"
			case "retry", "budget exhausted":
				in.State.Attached = false
				next := now.Add(time.Minute)
				in.NextCheckAt = &next
				wantStatus = "pending"
				wantState = "queued"
				if kind == "budget exhausted" {
					d.AutoCheckCount = in.Policy.MaxAutoChecks - 1
					wantState = "idle"
				}
			case "permanent failure":
				in.Permanent = true
				in.FailureCode = "provider_setup"
				in.State.Attached = false
				wantStatus = "failed"
			case "expired proof":
				d.Ownership = models.DomainObservation{Status: models.DomainPending}
				d.ReservationExpiresAt = now
				wantStatus = ""
			}
			responses := []bson.D{domainContractCursor(mt, "project_domains", d), domainContractCount(mt, 1)}
			if wantStatus != "" {
				if kind == "activate" || kind == "inactive project" {
					n := int64(1)
					if kind == "inactive project" {
						n = 0
					}
					responses = append(responses, domainContractCount(mt, n), domainContractCount(mt, 1))
				}
				if kind == "retry" {
					responses = append(responses, domainContractWrite(1))
				}
				responses = append(responses, domainContractWrite(1))
				if wantStatus != "active" {
					responses = append(responses, domainContractWrite(1))
				}
				responses = append(responses, domainContractWrite(1), domainContractWrite(1))
			}
			domainContractTransaction(mt, responses...)
			err := NewProjectDomainRepository(mt.DB).FinishCheck(context.Background(), in)
			if wantStatus == "" {
				if !errors.Is(err, ErrDomainBusy) || len(domainContractCommands(mt, "update", "project_domains")) != 0 {
					mt.Fatalf("expired proof=%v", err)
				}
				return
			}
			if err != nil {
				mt.Fatal(err)
			}
			domainContractTransactionScope(mt, s)
			replacement := domainContractUpdate(mt, "project_domains", 0)
			domainContractEqual(mt, replacement.Lookup("q").Document(), bson.M{"_id": d.ID, "version": d.Version})
			var stored models.ProjectDomain
			if err = bson.Unmarshal(replacement.Lookup("u").Document(), &stored); err != nil {
				mt.Fatal(err)
			}
			if stored.Status != wantStatus || stored.OperationState != wantState || stored.AutoCheckCount != d.AutoCheckCount+1 || stored.LastCheckedAt == nil || !stored.LastCheckedAt.Equal(now) {
				mt.Fatalf("stored=%+v", stored)
			}
			if kind == "activate" && stored.VerifiedAt == nil {
				mt.Fatal("activation timestamp missing")
			}
			if kind == "temporarily unavailable" && (stored.DNS.Status != models.DomainReady || stored.LastErrorMessage != "Domain check is temporarily unavailable") {
				mt.Fatal("positive evidence not preserved")
			}
			if kind == "definite negative" && stored.DNS.Status != models.DomainPending {
				mt.Fatal("adverse evidence discarded")
			}
			if kind == "permanent failure" && stored.LastErrorMessage != "Domain provider setup needs attention" {
				mt.Fatal("unsafe provider error")
			}
			if kind == "retry" {
				job := domainContractInsert(mt, "project_domain_jobs", 0)
				if job.Lookup("kind").StringValue() != "check" || stored.NextCheckAt == nil {
					mt.Fatal("retry missing")
				}
			} else if len(domainContractCommands(mt, "insert", "project_domain_jobs")) != 0 {
				mt.Fatal("unexpected retry")
			}
			domainContractEqual(mt, domainContractUpdate(mt, "project_domain_jobs", 0).Lookup("q").Document(), jobLeaseFilter(j))
			if wantStatus != "active" {
				domainContractEqual(mt, domainContractUpdate(mt, "projects", 0).Lookup("q").Document(), bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "primaryDomainId": d.ID})
			}
			audit := domainContractInsert(mt, "project_domain_events", 0)
			if audit.Lookup("actorType").StringValue() != "system" {
				mt.Fatal("worker actor missing")
			}
			payload, err := json.Marshal(stored)
			if err != nil {
				mt.Fatal(err)
			}
			if strings.Contains(string(payload), "deploymentTargetId") || strings.Contains(string(payload), "bindingHash") {
				mt.Fatal("configuration leaked through domain response")
			}
		})
	}
}

func TestDomainContractLeasesAndProviderSlots(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, priorStatus := range []string{"queued", "leased"} {
		priorStatus := priorStatus
		mt.Run("lease "+priorStatus, func(mt *mtest.T) {
			_, _, j, now := domainContractFixture()
			j.Status = priorStatus
			j.Attempts = 2
			mt.AddMockResponses(domainContractValue(mt, j))
			got, err := NewProjectDomainRepository(mt.DB).LeaseNext(context.Background(), "next-worker", now)
			if err != nil || got == nil || got.Attempts != 3 || got.Recovered != (priorStatus == "leased") || got.WorkerID != "next-worker" || got.LeaseID.IsZero() || got.LeaseID == j.LeaseID || !got.LeaseUntil.Equal(now.Add(30*time.Second)) {
				mt.Fatalf("lease=%+v %v", got, err)
			}
			cmd := domainContractCommand(mt, "findAndModify", "project_domain_jobs", 0)
			domainContractEqual(mt, cmd.Lookup("query").Document(), bson.M{"$or": bson.A{bson.M{"status": "queued", "dueAt": bson.M{"$lte": now}}, bson.M{"status": "leased", "leaseUntil": bson.M{"$lte": now}}}})
			domainContractEqual(mt, cmd.Lookup("sort").Document(), bson.M{"dueAt": 1})
		})
	}
	mt.Run("empty worker and empty queue", func(mt *mtest.T) {
		r := NewProjectDomainRepository(mt.DB)
		if _, err := r.LeaseNext(context.Background(), "", time.Now()); !errors.Is(err, ErrDomainBusy) {
			mt.Fatal(err)
		}
		if len(mt.GetAllStartedEvents()) != 0 {
			mt.Fatal("invalid worker queried")
		}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "value", Value: nil}))
		got, err := r.LeaseNext(context.Background(), "worker", time.Now())
		if got != nil || err != nil {
			mt.Fatalf("empty queue=%+v %v", got, err)
		}
	})
	mt.Run("provider attempts require bounded current lease", func(mt *mtest.T) {
		_, _, j, now := domainContractFixture()
		j.Kind = "remove"
		j.ProviderAttempts = 2
		mt.AddMockResponses(domainContractValue(mt, j))
		got, err := NewProjectDomainRepository(mt.DB).BeginRemovalProviderAttempt(context.Background(), j, now, 4)
		if err != nil || got.ProviderAttempts != 2 {
			mt.Fatalf("attempt=%+v %v", got, err)
		}
		cmd := domainContractCommand(mt, "findAndModify", "project_domain_jobs", 0)
		want := jobLeaseFilter(j)
		want["kind"] = "remove"
		want["version"] = j.Version
		want["leaseUntil"] = bson.M{"$gt": now}
		want["$or"] = bson.A{bson.M{"providerAttempts": bson.M{"$lt": 4}}, bson.M{"providerAttempts": bson.M{"$exists": false}}}
		domainContractEqual(mt, cmd.Lookup("query").Document(), want)
		if !cmd.Lookup("new").Boolean() {
			mt.Fatal("returned attempt predates consumption")
		}
		domainContractEqual(mt, cmd.Lookup("update").Document(), bson.M{"$inc": bson.M{"providerAttempts": 1}})
	})
	mt.Run("exhausted attempts are stale", func(mt *mtest.T) {
		_, _, j, now := domainContractFixture()
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "value", Value: nil}))
		_, err := NewProjectDomainRepository(mt.DB).BeginRemovalProviderAttempt(context.Background(), j, now, 4)
		if !errors.Is(err, ErrDomainVersion) {
			mt.Fatal(err)
		}
	})
	for _, kind := range []string{"free", "expired settled", "occupied", "expired ambiguous"} {
		kind := kind
		mt.Run("slot "+kind, func(mt *mtest.T) {
			s, d, j, now := domainContractFixture()
			mt.AddMockResponses(domainContractWrite(1))
			responses := []bson.D{domainContractWrite(1)}
			existing := models.DomainProviderSlot{ID: "target/0", DomainID: d.ID, LeaseID: primitive.NewObjectID(), LeaseUntil: now.Add(-time.Second)}
			if kind == "occupied" {
				existing.LeaseUntil = now.Add(time.Second)
			}
			if kind == "free" {
				responses = append(responses, domainContractCursor(mt, "project_domain_provider_slots"))
			} else {
				responses = append(responses, domainContractCursor(mt, "project_domain_provider_slots", existing))
				if kind != "occupied" {
					n := int64(0)
					if kind == "expired ambiguous" {
						n = 1
					}
					responses = append(responses, domainContractCount(mt, n))
				}
			}
			blocked := kind == "occupied" || kind == "expired ambiguous"
			if !blocked {
				responses = append(responses, domainContractWrite(1))
			}
			domainContractTransaction(mt, responses...)
			got, err := NewProjectDomainRepository(mt.DB).AcquireProviderSlot(context.Background(), j, "target", 1, now)
			if blocked {
				var limit *DomainRateLimitError
				if got != nil || !errors.As(err, &limit) || limit.RetryAfter != time.Second {
					mt.Fatalf("slot=%+v %v", got, err)
				}
				if len(domainContractCommands(mt, "update", "project_domain_provider_slots")) != 0 {
					mt.Fatal("overwrote occupied slot")
				}
				return
			}
			if err != nil || got.ID != "target/0" || got.DomainID != d.ID || !got.LeaseUntil.Equal(now.Add(30*time.Second)) {
				mt.Fatalf("slot=%+v %v", got, err)
			}
			domainContractTransactionScope(mt, s)
			update := domainContractUpdate(mt, "project_domain_provider_slots", 0)
			if !update.Lookup("upsert").Boolean() {
				mt.Fatal("slot not upserted")
			}
			domainContractEqual(mt, update.Lookup("q").Document(), bson.M{"_id": "target/0"})
		})
	}
	for _, matches := range []int32{0, 1} {
		matches := matches
		mt.Run("renew matched "+string(rune('0'+matches)), func(mt *mtest.T) {
			_, d, j, now := domainContractFixture()
			slot := models.DomainProviderSlot{ID: "target/0", DomainID: d.ID, LeaseID: primitive.NewObjectID()}
			mt.AddMockResponses(domainContractWrite(matches))
			if matches == 1 {
				mt.AddMockResponses(domainContractWrite(1))
			}
			err := NewProjectDomainRepository(mt.DB).RenewProviderLease(context.Background(), j, slot, now)
			if matches == 0 {
				if !errors.Is(err, ErrDomainVersion) || len(domainContractCommands(mt, "update", "project_domain_provider_slots")) != 0 {
					mt.Fatalf("stale renewal=%v", err)
				}
				return
			}
			if err != nil {
				mt.Fatal(err)
			}
			filter := jobLeaseFilter(j)
			filter["leaseUntil"] = bson.M{"$gt": now}
			domainContractEqual(mt, domainContractUpdate(mt, "project_domain_jobs", 0).Lookup("q").Document(), filter)
			domainContractEqual(mt, domainContractUpdate(mt, "project_domain_provider_slots", 0).Lookup("q").Document(), bson.M{"_id": slot.ID, "leaseId": slot.LeaseID, "leaseUntil": bson.M{"$gt": now}})
		})
	}
	for _, pending := range []int64{0, 1} {
		pending := pending
		mt.Run("release pending "+string(rune('0'+pending)), func(mt *mtest.T) {
			_, d, _, _ := domainContractFixture()
			slot := models.DomainProviderSlot{ID: "target/0", DomainID: d.ID, LeaseID: primitive.NewObjectID()}
			mt.AddMockResponses(domainContractCount(mt, pending))
			if pending == 0 {
				mt.AddMockResponses(domainContractWrite(1))
			}
			err := NewProjectDomainRepository(mt.DB).ReleaseProviderSlot(context.Background(), slot)
			if pending > 0 {
				if !errors.Is(err, ErrDomainQuarantined) || len(domainContractCommands(mt, "delete", "project_domain_provider_slots")) != 0 {
					mt.Fatalf("ambiguous release=%v", err)
				}
				return
			}
			if err != nil {
				mt.Fatal(err)
			}
			cmd := domainContractCommand(mt, "delete", "project_domain_provider_slots", 0)
			domainContractEqual(mt, cmd.Lookup("deletes").Array().Index(0).Value().Document().Lookup("q").Document(), bson.M{"_id": slot.ID, "leaseId": slot.LeaseID})
		})
	}
}

func TestDomainContractDispatch(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	cases := []struct {
		name, kind string
		failAt     int
		want       error
	}{
		{"attach", "attach", 0, nil}, {"detach", "detach", 0, nil},
		{"stale version", "attach", 1, ErrDomainVersion},
		{"legacy pending", "attach", 2, ErrDomainQuarantined},
		{"inactive tenant", "attach", 3, ErrDomainNotFound},
		{"lost lease", "attach", 4, ErrDomainVersion},
		{"ambiguous operation", "attach", 5, ErrDomainQuarantined},
		{"capacity", "attach", 6, &DomainRateLimitError{RetryAfter: time.Second}},
	}
	for _, tc := range cases {
		tc := tc
		mt.Run(tc.name, func(mt *mtest.T) {
			s, d, j, now := domainContractFixture()
			in := models.DomainOperationInput{Job: j, Kind: tc.kind, Now: now, MaxConcurrent: 2, TargetBinding: "binding"}
			if tc.failAt == 1 {
				in.Job.Version++
			}
			mt.AddMockResponses(domainContractCursor(mt, "project_domains", d), domainContractWrite(1))
			responses := []bson.D{domainContractCursor(mt, "project_domains", d)}
			for phase := 2; phase <= 7; phase++ {
				if tc.failAt > 0 && phase > tc.failAt {
					break
				}
				switch phase {
				case 2:
					n := int64(0)
					if tc.failAt == 2 {
						n = 1
					}
					responses = append(responses, domainContractValue(mt, domainContractAuthority()), domainContractCount(mt, n))
				case 3:
					if tc.kind != "detach" {
						n := int32(1)
						if tc.failAt == 3 {
							n = 0
						}
						responses = append(responses, domainContractWrite(1), domainContractWrite(n))
					}
				case 4:
					n := int64(1)
					if tc.failAt == 4 {
						n = 0
					}
					responses = append(responses, domainContractCount(mt, n))
				case 5:
					n := int64(0)
					if tc.failAt == 5 {
						n = 1
					}
					responses = append(responses, domainContractCount(mt, n))
				case 6:
					n := int64(0)
					if tc.failAt == 6 {
						n = 2
					}
					responses = append(responses, domainContractWrite(1), domainContractCount(mt, n))
				case 7:
					responses = append(responses, domainContractWrite(1), domainContractWrite(1))
				}
			}
			domainContractTransaction(mt, responses...)
			got, err := NewProjectDomainRepository(mt.DB).RecordDispatch(context.Background(), in)
			if tc.want != nil {
				if _, ok := tc.want.(*DomainRateLimitError); ok {
					var rate *DomainRateLimitError
					if !errors.As(err, &rate) || rate.RetryAfter != time.Second {
						mt.Fatalf("capacity=%v", err)
					}
				} else if !errors.Is(err, tc.want) {
					mt.Fatalf("dispatch=%v; want %v", err, tc.want)
				}
				if got != nil || len(domainContractCommands(mt, "insert", "project_domain_operations")) != 0 {
					mt.Fatal("invalid dispatch recorded")
				}
				return
			}
			if err != nil || got == nil || got.DomainID != d.ID || got.JobID != j.ID || got.LeaseID != j.LeaseID || got.AuthorityGeneration != 7 || got.BindingHash != "binding" || got.Outcome != "dispatched" {
				mt.Fatalf("dispatch=%+v %v", got, err)
			}
			domainContractTransactionScope(mt, s)
			if tc.kind == "detach" {
				if len(domainContractCommands(mt, "update", "projects")) != 0 || len(domainContractCommands(mt, "update", "tenants")) != 0 {
					mt.Fatal("detach requires live destination")
				}
			} else {
				domainContractEqual(mt, domainContractUpdate(mt, "tenants", 0).Lookup("q").Document(), bson.M{"_id": s.TenantID, "isActive": true})
			}
			domainContractEqual(mt, domainContractUpdate(mt, "project_domains", 0).Lookup("q").Document(), bson.M{"_id": d.ID, "version": d.Version})
			domainContractEqual(mt, domainContractUpdate(mt, "project_domains", 0).Lookup("u").Document(), bson.M{"$set": bson.M{"operationState": "in_flight"}})
		})
	}
}

func TestDomainContractOperationSettlement(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, kind := range []string{"quarantine job", "ambiguous exact attempt", "late ambiguous attempt", "attach acknowledged", "attach rejected", "ack stale generation", "ack deleted claim"} {
		kind := kind
		mt.Run(kind, func(mt *mtest.T) {
			s, d, j, now := domainContractFixture()
			op := models.DomainOperation{ID: primitive.NewObjectID(), DomainID: d.ID, JobID: j.ID, LeaseID: j.LeaseID, TenantID: s.TenantID, ProjectID: s.ProjectID, Version: j.Version, TargetID: d.DeploymentTargetID, Hostname: d.Hostname, Kind: "attach"}
			responses := []bson.D{}
			switch kind {
			case "quarantine job":
				responses = append(responses, domainContractCursor(mt, "project_domains", d), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			case "ambiguous exact attempt":
				responses = append(responses, domainContractWrite(1), domainContractCursor(mt, "project_domains", d), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			case "late ambiguous attempt":
				responses = append(responses, domainContractWrite(0))
			default:
				responses = append(responses, domainContractWrite(1))
				if kind == "ack deleted claim" {
					responses = append(responses, domainContractCursor(mt, "project_domains"))
				} else {
					if kind == "ack stale generation" {
						d.Version++
					}
					responses = append(responses, domainContractCursor(mt, "project_domains", d))
					responses = append(responses, domainContractWrite(1), domainContractWrite(1))
				}
			}
			domainContractTransaction(mt, responses...)
			r := NewProjectDomainRepository(mt.DB)
			var err error
			switch kind {
			case "quarantine job":
				err = r.QuarantineJob(context.Background(), j, now)
			case "ambiguous exact attempt", "late ambiguous attempt":
				err = r.MarkOperationAmbiguous(context.Background(), op, j, now)
			default:
				err = r.ApplyOperationAcknowledgement(context.Background(), op, kind != "attach rejected", now)
			}
			if kind == "late ambiguous attempt" {
				if !errors.Is(err, ErrDomainVersion) || len(domainContractCommands(mt, "find", "project_domains")) != 0 {
					mt.Fatalf("late ambiguity=%v", err)
				}
				return
			}
			if err != nil {
				mt.Fatal(err)
			}
			domainContractTransactionScope(mt, s)
			if kind == "ack deleted claim" {
				if len(domainContractCommands(mt, "update", "project_domains")) != 0 {
					mt.Fatal("ack recreated deleted claim")
				}
				return
			}
			update := domainContractUpdate(mt, "project_domains", 0)
			switch kind {
			case "quarantine job", "ambiguous exact attempt":
				set := update.Lookup("u", "$set").Document()
				if set.Lookup("operationState").StringValue() != "quarantined" || set.Lookup("lastErrorMessage").StringValue() != "A provider operation needs support reconciliation" {
					mt.Fatal("quarantine state missing")
				}
				domainContractEqual(mt, domainContractUpdate(mt, "projects", 0).Lookup("q").Document(), bson.M{"_id": s.ProjectID, "tenantId": s.TenantID, "primaryDomainId": d.ID})
				domainContractEqual(mt, domainContractUpdate(mt, "project_domain_jobs", 0).Lookup("q").Document(), jobLeaseFilter(j))
				if kind == "ambiguous exact attempt" {
					domainContractEqual(mt, domainContractUpdate(mt, "project_domain_operations", 0).Lookup("q").Document(), bson.M{"_id": op.ID, "domainId": d.ID, "jobId": j.ID, "leaseId": j.LeaseID, "version": j.Version, "targetId": d.DeploymentTargetID, "outcome": "dispatched"})
				}
			default:
				set := update.Lookup("u", "$set").Document()
				if kind != "attach rejected" && set.Lookup("attachmentProvenance").StringValue() != "created" {
					mt.Fatal("attach provenance missing")
				}
				if kind == "ack stale generation" {
					if _, err := set.LookupErr("operationState"); err == nil {
						mt.Fatal("old acknowledgement altered current generation")
					}
				} else if set.Lookup("operationState").StringValue() != "queued" {
					mt.Fatal("ack not rescheduled")
				}
			}
		})
	}
	mt.Run("mismatched ambiguity never queries", func(mt *mtest.T) {
		_, d, j, now := domainContractFixture()
		op := models.DomainOperation{ID: primitive.NewObjectID(), DomainID: d.ID, JobID: j.ID, LeaseID: primitive.NewObjectID(), TenantID: j.TenantID, ProjectID: j.ProjectID, Version: j.Version}
		if err := NewProjectDomainRepository(mt.DB).MarkOperationAmbiguous(context.Background(), op, j, now); !errors.Is(err, ErrDomainVersion) {
			mt.Fatal(err)
		}
		if len(mt.GetAllStartedEvents()) != 0 {
			mt.Fatal("mismatched operation touched database")
		}
	})
}

func TestDomainContractRemovalAndExpiry(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, kind := range []string{"release", "release ambiguous", "release stale lease", "failure retry", "failure terminal"} {
		kind := kind
		mt.Run(kind, func(mt *mtest.T) {
			s, d, j, now := domainContractFixture()
			d.Status = "removing"
			j.Kind = "remove"
			responses := []bson.D{domainContractCursor(mt, "project_domains", d)}
			if strings.HasPrefix(kind, "release") {
				n := int64(0)
				if kind == "release ambiguous" {
					n = 1
				}
				responses = append(responses, domainContractCount(mt, n))
				if n == 0 {
					n = 1
					if kind == "release stale lease" {
						n = 0
					}
					responses = append(responses, domainContractCount(mt, n))
					if n == 1 {
						responses = append(responses, domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
					}
				}
			} else {
				responses = append(responses, domainContractCount(mt, 1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			}
			domainContractTransaction(mt, responses...)
			r := NewProjectDomainRepository(mt.DB)
			var err error
			if strings.HasPrefix(kind, "release") {
				err = r.ReleaseSettledClaim(context.Background(), j, now)
			} else {
				err = r.RecordRemovalFailure(context.Background(), j, now, now.Add(time.Minute), "timeout", kind == "failure terminal")
			}
			if kind == "release ambiguous" || kind == "release stale lease" {
				want := ErrDomainQuarantined
				if kind == "release stale lease" {
					want = ErrDomainVersion
				}
				if !errors.Is(err, want) || len(domainContractCommands(mt, "delete", "project_domains")) != 0 {
					mt.Fatalf("unsafe release=%v", err)
				}
				return
			}
			if err != nil {
				mt.Fatal(err)
			}
			domainContractTransactionScope(mt, s)
			if kind == "release" {
				cmd := domainContractCommand(mt, "delete", "project_domains", 0)
				domainContractEqual(mt, cmd.Lookup("deletes").Array().Index(0).Value().Document().Lookup("q").Document(), bson.M{"_id": d.ID, "version": d.Version})
			} else {
				var stored models.ProjectDomain
				if err = bson.Unmarshal(domainContractUpdate(mt, "project_domains", 0).Lookup("u").Document(), &stored); err != nil {
					mt.Fatal(err)
				}
				want := "queued"
				if kind == "failure terminal" {
					want = "failed"
				}
				if stored.OperationState != want || stored.LastErrorCode != "timeout" || (stored.NextAttemptAt == nil) != (kind == "failure terminal") {
					mt.Fatalf("failure=%+v", stored)
				}
				domainContractEqual(mt, domainContractUpdate(mt, "project_domain_jobs", 0).Lookup("q").Document(), jobLeaseFilter(j))
			}
		})
	}
	mt.Run("expiry rechecks current claim before removal", func(mt *mtest.T) {
		s, d, _, now := domainContractFixture()
		d.ReservationExpiresAt = now
		alreadyVerified := d
		alreadyVerified.ID = primitive.NewObjectID()
		currentVerified := alreadyVerified
		currentVerified.Ownership.Status = models.DomainReady
		mt.AddMockResponses(domainContractCursor(mt, "project_domains", d, alreadyVerified))
		domainContractTransaction(mt, domainContractCursor(mt, "project_domains", d), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
		domainContractTransaction(mt, domainContractCursor(mt, "project_domains", currentVerified))
		err := NewProjectDomainRepository(mt.DB).ExpireUnverifiedClaims(context.Background(), now)
		if err != nil {
			mt.Fatal(err)
		}
		cmd := domainContractCommand(mt, "find", "project_domains", 0)
		if cmd.Lookup("limit").Int64() != 100 {
			mt.Fatal("expiry scan unbounded")
		}
		domainContractEqual(mt, cmd.Lookup("filter").Document(), bson.M{"ownershipStatus.status": bson.M{"$ne": models.DomainReady}, "reservationExpiresAt": bson.M{"$lte": now}, "status": bson.M{"$ne": "removing"}, "imported": bson.M{"$ne": true}, "operationState": bson.M{"$nin": bson.A{"quarantined", "reconciling"}}})
		if len(domainContractCommands(mt, "update", "project_domains")) != 1 || len(domainContractCommands(mt, "insert", "project_domain_jobs")) != 1 {
			mt.Fatal("verified claim was expired")
		}
		var stored models.ProjectDomain
		if err = bson.Unmarshal(domainContractUpdate(mt, "project_domains", 0).Lookup("u").Document(), &stored); err != nil {
			mt.Fatal(err)
		}
		if stored.Status != "removing" || stored.Version != d.Version+1 || stored.TenantID != s.TenantID {
			mt.Fatalf("expired=%+v", stored)
		}
	})
}

func TestDomainContractDeletionAndRecovery(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("project deletion retains quarantine evidence", func(mt *mtest.T) {
		s, d, _, now := domainContractFixture()
		q := d
		q.ID = primitive.NewObjectID()
		q.OperationState = "quarantined"
		imported := d
		imported.ID = primitive.NewObjectID()
		imported.Imported = true
		removing := d
		removing.ID = primitive.NewObjectID()
		removing.Status = "removing"
		domainContractTransaction(mt, domainContractWrite(1), domainContractCursor(mt, "project_domains", d, q, imported, removing), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractCount(mt, 1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
		err := NewProjectDomainRepository(mt.DB).PrepareProjectDomainDeletion(context.Background(), s, now)
		if err != nil {
			mt.Fatal(err)
		}
		domainContractTransactionScope(mt, s)
		domainContractEqual(mt, domainContractUpdate(mt, "projects", 0).Lookup("q").Document(), bson.M{"_id": s.ProjectID, "tenantId": s.TenantID})
		domainContractEqual(mt, domainContractCommand(mt, "find", "project_domains", 0).Lookup("filter").Document(), domainFilter(s))
		if len(domainContractCommands(mt, "insert", "project_domain_jobs")) != 2 || len(domainContractCommands(mt, "update", "project_domains")) != 3 {
			mt.Fatal("deletion queued quarantined or already removing claim")
		}
		var stored models.ProjectDomain
		if err = bson.Unmarshal(domainContractUpdate(mt, "project_domains", 1).Lookup("u").Document(), &stored); err != nil {
			mt.Fatal(err)
		}
		if stored.OperationState != "quarantined" || stored.Status != "removing" || stored.Version != q.Version+1 {
			mt.Fatalf("quarantine evidence=%+v", stored)
		}
	})
	for _, remove := range []bool{false, true} {
		remove := remove
		name := "resume reconcile"
		if remove {
			name = "resume removal"
		}
		mt.Run(name, func(mt *mtest.T) {
			s, d, _, now := domainContractFixture()
			d.OperationState = "quarantined"
			d.Ownership.Status = models.DomainReady
			if remove {
				d.Status = "removing"
			}
			responses := []bson.D{domainContractCursor(mt, "project_domains", d), domainContractValue(mt, domainContractAuthority()), domainContractCount(mt, 0), domainContractCount(mt, 0)}
			if !remove {
				responses = append(responses, domainContractWrite(1))
			}
			responses = append(responses, domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1), domainContractWrite(1))
			domainContractTransaction(mt, responses...)
			in := models.DomainMutationInput{Scope: s, DomainID: d.ID, Now: now, Operator: "support-operator", Reason: "provider operation settled", TargetBinding: "binding"}
			err := NewProjectDomainRepository(mt.DB).ResumeQuarantinedDomain(context.Background(), in, "target")
			if err != nil {
				mt.Fatal(err)
			}
			domainContractTransactionScope(mt, s)
			update := domainContractUpdate(mt, "project_domains", 0)
			domainContractEqual(mt, update.Lookup("q").Document(), domainFilterWithID(s, d.ID))
			var stored models.ProjectDomain
			if err = bson.Unmarshal(update.Lookup("u").Document(), &stored); err != nil {
				mt.Fatal(err)
			}
			wantKind := "reconcile"
			wantStatus := "pending"
			if remove {
				wantKind = "remove"
				wantStatus = "removing"
			}
			if stored.Status != wantStatus || stored.Version != d.Version+1 || stored.OperationState != "queued" {
				mt.Fatalf("resumed=%+v", stored)
			}
			job := domainContractInsert(mt, "project_domain_jobs", 0)
			if job.Lookup("kind").StringValue() != wantKind || !job.Lookup("manual").Boolean() {
				mt.Fatal("resume must schedule manual work")
			}
			audit := domainContractInsert(mt, "project_domain_events", 0)
			if audit.Lookup("actorType").StringValue() != "operator" || audit.Lookup("operator").StringValue() != in.Operator {
				mt.Fatal("operator audit identity missing")
			}
			operatorEvent := domainContractInsert(mt, "project_domain_operator_events", 0)
			if operatorEvent.Lookup("reason").StringValue() != in.Reason || operatorEvent.Lookup("details", "domainId").ObjectID() != d.ID {
				mt.Fatal("operator recovery reason missing")
			}
		})
	}
}

func TestDomainContractAuthorityAdmission(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("legacy lookup combines explicit ownership evidence", func(mt *mtest.T) {
		s, d, _, _ := domainContractFixture()
		schema, credential := primitive.NewObjectID(), primitive.NewObjectID()
		mt.AddMockResponses(domainContractCursor(mt, "project_domains", bson.M{"deploymentTargetId": "target"}), domainContractCursor(mt, "project_domain_authorities", domainContractAuthority()))
		in := models.DomainLegacyDispatch{TenantID: s.TenantID, ProjectID: s.ProjectID, SchemaID: schema, SchemaName: "domains", CredentialID: credential, ProviderProjectID: "provider-project", ProviderDomainRequest: true, Hostname: "APP.EXAMPLE.COM."}
		rows, err := NewProjectDomainRepository(mt.DB).LegacyAuthorities(context.Background(), in)
		if err != nil || len(rows) != 1 || rows[0].ID != "target" {
			mt.Fatalf("authorities=%+v %v", rows, err)
		}
		domainContractEqual(mt, domainContractCommand(mt, "find", "project_domains", 0).Lookup("filter").Document(), bson.M{"hostname": d.Hostname})
		cmd := domainContractCommand(mt, "find", "project_domain_authorities", 0)
		domainContractEqual(mt, cmd.Lookup("filter").Document(), bson.M{"$or": bson.A{bson.M{"providerTargetKey": "vercel:provider-project"}, bson.M{"_id": "target"}, bson.M{"sources": bson.M{"$elemMatch": bson.M{"tenantId": s.TenantID, "projectId": s.ProjectID, "schemaId": schema}}}, bson.M{"credentialIds": credential}}})
		if cmd.Lookup("limit").Int64() != 2 {
			mt.Fatal("ambiguous authority scan must be bounded")
		}
	})
	for _, kind := range []string{"unconfigured", "staged", "native denied", "multiple denied", "ambiguous provider denied"} {
		kind := kind
		mt.Run(kind, func(mt *mtest.T) {
			a := domainContractAuthority()
			in := models.DomainLegacyDispatch{}
			want := error(nil)
			switch kind {
			case "staged":
				a.Mode = "staged"
				in.ProviderProjectID = "provider-project"
				mt.AddMockResponses(domainContractCursor(mt, "project_domain_authorities", a))
			case "native denied":
				in.ProviderProjectID = "provider-project"
				mt.AddMockResponses(domainContractCursor(mt, "project_domain_authorities", a))
				want = ErrDomainAuthority
			case "multiple denied":
				in.ProviderProjectID = "provider-project"
				other := a
				other.ID = "other"
				mt.AddMockResponses(domainContractCursor(mt, "project_domain_authorities", a, other))
				want = ErrDomainAuthority
			case "ambiguous provider denied":
				in.AmbiguousProviderScope = true
				mt.AddMockResponses(domainContractCount(mt, 1))
				want = ErrDomainAuthority
			}
			err := NewProjectDomainRepository(mt.DB).CheckLegacyDomainAdmission(context.Background(), in)
			if !errors.Is(err, want) {
				mt.Fatalf("admission=%v want %v", err, want)
			}
			if kind == "unconfigured" && len(mt.GetAllStartedEvents()) != 0 {
				mt.Fatal("no evidence should not query")
			}
			if kind == "ambiguous provider denied" {
				cmd := domainContractCommand(mt, "aggregate", "project_domain_authorities", 0)
				domainContractEqual(mt, cmd.Lookup("pipeline").Array().Index(0).Value().Document().Lookup("$match").Document(), bson.M{"providerTargetKey": bson.M{"$regex": "^vercel:"}})
			}
		})
	}
	mt.Run("empty binding still requires populated authority", func(mt *mtest.T) {
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "value", Value: nil}))
		_, err := NewProjectDomainRepository(mt.DB).LockDomainAuthority(context.Background(), "target", "", "native")
		if !errors.Is(err, ErrDomainAuthority) {
			mt.Fatal(err)
		}
		domainContractEqual(mt, domainContractCommand(mt, "findAndModify", "project_domain_authorities", 0).Lookup("query").Document(), bson.M{"_id": "target", "mode": bson.M{"$in": []string{"native"}}, "bindingHash": bson.M{"$type": "string", "$ne": ""}})
	})
	for _, kind := range []string{"matching", "rebound", "wrong mode"} {
		kind := kind
		mt.Run("target "+kind, func(mt *mtest.T) {
			target := models.DomainDeploymentTarget{ID: "target", Provider: "vercel", ProjectID: "provider-project", TokenEnv: "PROVIDER_TOKEN"}
			a := domainContractAuthority()
			a.BindingHash = models.DomainTargetBinding(target)
			if kind == "rebound" {
				a.BindingHash = "old-binding"
			}
			if kind == "wrong mode" {
				a.Mode = "staged"
			}
			mt.AddMockResponses(domainContractCursor(mt, "project_domain_authorities", a))
			err := NewProjectDomainRepository(mt.DB).CheckDomainTarget(context.Background(), target, "native")
			if kind == "matching" {
				if err != nil {
					mt.Fatal(err)
				}
			} else if !errors.Is(err, ErrDomainAuthority) {
				mt.Fatal(err)
			}
			cmd := domainContractCommand(mt, "find", "project_domain_authorities", 0)
			domainContractEqual(mt, cmd.Lookup("filter").Document(), bson.M{"_id": "target"})
			domainContractEqual(mt, cmd.Lookup("readConcern").Document(), bson.M{"level": "majority"})
		})
	}
	mt.Run("legacy writes lock staged binding", func(mt *mtest.T) {
		a := domainContractAuthority()
		a.Mode = "staged"
		mt.AddMockResponses(domainContractCursor(mt, "project_domain_authorities", a), domainContractValue(mt, a))
		err := NewProjectDomainRepository(mt.DB).CheckLegacyDomainWrite(context.Background(), models.DomainLegacyDispatch{ProviderProjectID: "provider-project"})
		if err != nil {
			mt.Fatal(err)
		}
		domainContractEqual(mt, domainContractCommand(mt, "findAndModify", "project_domain_authorities", 0).Lookup("query").Document(), bson.M{"_id": "target", "mode": bson.M{"$in": []string{"staged"}}, "bindingHash": "binding"})
	})
	mt.Run("legacy acknowledgements are conditional and bounded", func(mt *mtest.T) {
		r := NewProjectDomainRepository(mt.DB)
		op := models.DomainLegacyOperation{ID: primitive.NewObjectID(), TargetID: "target", Generation: 7}
		if err := r.AcknowledgeLegacyDomainOperation(context.Background(), op, "invented"); !errors.Is(err, ErrDomainBusy) {
			mt.Fatal(err)
		}
		if len(mt.GetAllStartedEvents()) != 0 {
			mt.Fatal("invalid acknowledgement queried")
		}
		mt.AddMockResponses(domainContractWrite(1))
		if err := r.AcknowledgeLegacyDomainOperation(context.Background(), op, "ambiguous"); err != nil {
			mt.Fatal(err)
		}
		domainContractEqual(mt, domainContractUpdate(mt, "project_domain_legacy_operations", 0).Lookup("q").Document(), bson.M{"_id": op.ID, "targetId": "target", "generation": int64(7), "outcome": "dispatched"})
	})
}
