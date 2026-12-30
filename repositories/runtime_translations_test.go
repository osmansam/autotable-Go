package repositories

import (
	"context"
	"testing"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func TestListRuntimeTranslationsReadsOnlyPublicFields(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("scoped projection", func(mt *mtest.T) {
		tenant, project := primitive.NewObjectID(), primitive.NewObjectID()
		mt.AddMockResponses(mtest.CreateCursorResponse(0, "test.translations", mtest.FirstBatch, bson.D{
			{Key: "translationKey", Value: "title"}, {Key: "sourceText", Value: "Hello"}, {Key: "translatedText", Value: "Merhaba"},
			{Key: "status", Value: models.TranslationStatusCurrent}, {Key: "isActive", Value: true},
		}))
		entries, err := NewLocalizationRepositoryWithCollections(mt.Coll, mt.Coll, mt.Coll).ListRuntimeTranslations(context.Background(), tenant, project, "tr")
		if err != nil || len(entries) != 1 || entries[0].TranslatedText != "Merhaba" {
			mt.Fatalf("entries = %#v, %v", entries, err)
		}
		command := mt.GetStartedEvent().Command
		filter := command.Lookup("filter").Document()
		if filter.Lookup("tenantId").ObjectID() != tenant || filter.Lookup("projectId").ObjectID() != project || filter.Lookup("locale").StringValue() != "tr" ||
			filter.Lookup("status").StringValue() != string(models.TranslationStatusCurrent) || !filter.Lookup("isActive").Boolean() {
			mt.Fatalf("filter = %s", filter)
		}
		projection := command.Lookup("projection").Document()
		for _, field := range []string{"translationKey", "resourceType", "resourceId", "propertyPath", "sourceText", "translatedText", "status", "isActive"} {
			if _, err := projection.LookupErr(field); err != nil {
				mt.Fatalf("projection misses %s: %s", field, projection)
			}
		}
	})
}
