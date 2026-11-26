//go:build integration

package repositories

import (
	"context"
	"os"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

func TestDomainRegistryDurabilityOverridesWeakClientWriteConcern(t *testing.T) {
	f, _, scope := domainFixture(t)
	var mu sync.Mutex
	var guardMajority, commitMajority bool
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		mu.Lock()
		defer mu.Unlock()
		concern, err := e.Command.LookupErr("writeConcern")
		if err != nil {
			return
		}
		doc, ok := concern.DocumentOK()
		if !ok {
			return
		}
		w, ok := doc.Lookup("w").StringValueOK()
		if !ok || w != "majority" {
			return
		}
		if e.CommandName == "commitTransaction" {
			commitMajority = true
		}
		if e.CommandName == "update" {
			name, _ := e.Command.Lookup("update").StringValueOK()
			if name == "project_domain_guards" {
				if _, err := e.Command.LookupErr("autocommit"); err != nil {
					guardMajority = true
				}
			}
		}
	}}
	client, err := mongo.Connect(f.Ctx, options.Client().ApplyURI(os.Getenv("AUTOTABLE_COLLABORATION_MONGO_URI")).SetWriteConcern(writeconcern.W1()).SetMonitor(monitor))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(f.Ctx)
	r := NewProjectDomainRepository(client.Database(f.DB.Name()))
	if _, err = r.Reserve(f.Ctx, domainInput(scope, "durable.example.com")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !guardMajority || !commitMajority {
		t.Fatalf("provider intent/claim could be acknowledged before durable majority: guard=%v commit=%v", guardMajority, commitMajority)
	}
}
