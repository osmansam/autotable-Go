// Command autotable-plan shows or changes one workspace's subscription plan.
// Workspace members have no API for this; only an operator with database access
// can change a plan.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/osmansam/autotableGo/internal/planusage"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("autotable-plan", flag.ContinueOnError)
	uri := flags.String("uri", "", "explicit database URI; never loaded from application .env")
	database := flags.String("database", "", "explicit database name")
	tenant := flags.String("tenant", "", "workspace slug; omit to list every workspace and its plan")
	plan := flags.String("plan", "", "starter, pro, corporate or enterprise; omit to show the current plan")
	usage := flags.Bool("usage", false, "compare every workspace with its plan limits; reads only")
	apply := flags.Bool("apply", false, "save the change; without it the change is only previewed")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *uri == "" || *database == "" {
		return errors.New("explicit --uri and --database are required")
	}
	if *usage && (*tenant != "" || *plan != "" || *apply) {
		return errors.New("--usage covers every workspace and cannot be combined with other actions")
	}
	if *tenant == "" && (*plan != "" || *apply) {
		return errors.New("--plan requires --tenant")
	}
	if *plan != "" && !models.ValidPlan(*plan) {
		return fmt.Errorf("unknown plan %q; use starter, pro, corporate or enterprise", *plan)
	}
	if *apply && *plan == "" {
		return errors.New("--apply requires --plan")
	}
	timeout := 30 * time.Second
	if *usage {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(*uri))
	if err != nil {
		return errors.New("database connection failed")
	}
	defer client.Disconnect(ctx)
	if *usage {
		return reportUsage(ctx, client.Database(*database), time.Now(), out)
	}
	if *tenant == "" {
		return listPlans(ctx, client.Database(*database), out)
	}
	return changePlan(ctx, client.Database(*database), *tenant, *plan, *apply, out)
}

func loadTenants(ctx context.Context, db *mongo.Database) ([]models.Tenant, error) {
	rows, err := db.Collection("tenants").Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "slug", Value: 1}}).SetProjection(bson.M{"slug": 1, "name": 1, "plan": 1}))
	if err != nil {
		return nil, errors.New("workspaces could not be read")
	}
	var tenants []models.Tenant
	if err := rows.All(ctx, &tenants); err != nil {
		return nil, errors.New("workspaces could not be read")
	}
	return tenants, nil
}

// reportUsage shows who would be affected if the limits blocked new items.
func reportUsage(ctx context.Context, db *mongo.Database, now time.Time, out io.Writer) error {
	tenants, err := loadTenants(ctx, db)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		plan := models.PlanFor(tenant.Plan)
		usage, err := planusage.Measure(ctx, db, tenant.ID, plan.Limits, now)
		if err != nil {
			return fmt.Errorf("usage of workspace %q could not be read", tenant.Slug)
		}
		for _, item := range usage {
			limit, state := "unlimited", "ok"
			if item.Limit != models.Unlimited {
				limit = strconv.FormatInt(item.Limit, 10)
				if item.Used > item.Limit {
					state = "OVER"
				} else if item.Used == item.Limit {
					state = "FULL"
				}
			}
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%d/%s\t%s\n", tenant.Slug, plan.Name, item.Key, item.Used, limit, state); err != nil {
				return err
			}
		}
	}
	return nil
}

func listPlans(ctx context.Context, db *mongo.Database, out io.Writer) error {
	tenants, err := loadTenants(ctx, db)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", tenant.Slug, models.PlanFor(tenant.Plan).Name, tenant.Name); err != nil {
			return err
		}
	}
	return nil
}

func changePlan(ctx context.Context, db *mongo.Database, slug, plan string, apply bool, out io.Writer) error {
	var tenant models.Tenant
	err := db.Collection("tenants").FindOne(ctx, bson.M{"slug": slug}).Decode(&tenant)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return fmt.Errorf("workspace %q not found", slug)
	}
	if err != nil {
		return errors.New("workspace could not be read")
	}
	current := models.PlanFor(tenant.Plan)
	if plan == "" {
		_, err = fmt.Fprintf(out, "%s: %s\n", slug, current.Name)
		return err
	}
	next := models.PlanFor(plan)
	if !apply {
		_, err = fmt.Fprintf(out, "%s: %s -> %s (preview; add --apply to save)\n", slug, current.Name, next.Name)
		return err
	}
	if _, err := db.Collection("tenants").UpdateOne(ctx, bson.M{"_id": tenant.ID}, bson.M{"$set": bson.M{"plan": plan, "updatedAt": time.Now().UTC()}}); err != nil {
		return errors.New("plan could not be saved")
	}
	_, err = fmt.Fprintf(out, "%s: %s -> %s (saved)\n", slug, current.Name, next.Name)
	return err
}
