package services

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
	"testing"
)

func TestWebsitePreparationRequiresNativeSharedRuntimeAuthority(t *testing.T) {
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, mode := range []string{"staged", "native", "missing shared credential"} {
		mt.Run(mode, func(mt *mtest.T) {
			c := sharedRoutingConfig(mt)
			s := NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), c)
			if mode == "missing shared credential" {
				c.RuntimeCredentials = nil
				s = NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), c)
			} else {
				mt.AddMockResponses(routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": "sites", "mode": mode, "bindingHash": models.DomainTargetBinding(c.Targets[0])}))
			}
			url, err := s.PrepareWebsiteURL(context.Background(), "northwind", "store")
			if mode == "native" {
				if err != nil || url != "https://northwind--store.sites.example.com" {
					mt.Fatalf("native site not ready: %s %v", url, err)
				}
			} else if err == nil {
				mt.Fatalf("unroutable website advertised ready in %s", mode)
			}
		})
	}
}
