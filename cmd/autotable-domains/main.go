package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/domainmigration"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"io"
	"net"
	"os"
	"time"
)

type commandOptions struct {
	Command, URI, URIEnv, Database, TargetID, Manifest, Report, Evidence string
	Operator, Reason, Hostname                                           string
	TenantID, ProjectID, DomainID, RecoveryID                            string
	Apply, Repair                                                        bool
	IncludeHistory                                                       bool
	Page, Limit                                                          int
	Timeout                                                              time.Duration
}

func parseOptions(args []string) (commandOptions, error) {
	var o commandOptions
	if len(args) == 0 {
		return o, fmt.Errorf("usage: autotable-domains preflight|status|impact|stage|fence|reconcile|cutover|recovery-challenge|recover|resolve-terminal|resume|renew-challenge|exclude-import [explicit database/target flags] [--apply]")
	}
	o.Command = args[0]
	commands := map[string]bool{"preflight": true, "status": true, "impact": true, "stage": true, "fence": true, "reconcile": true, "cutover": true, "recovery-challenge": true, "recover": true, "resolve-terminal": true, "resume": true, "renew-challenge": true, "exclude-import": true}
	if !commands[o.Command] {
		return o, fmt.Errorf("unknown domain command")
	}
	f := flag.NewFlagSet(o.Command, flag.ContinueOnError)
	f.StringVar(&o.URIEnv, "uri-env", "", "explicit environment variable containing the database URI")
	f.StringVar(&o.URI, "uri", "", "explicit database URI (prefer --uri-env to keep credentials out of process arguments)")
	f.StringVar(&o.Database, "database", "", "explicit database name; never inferred from app configuration")
	f.StringVar(&o.TargetID, "target-id", "", "exact deployment target ID")
	f.StringVar(&o.Manifest, "manifest", "", "reviewable migration-input JSON file")
	f.StringVar(&o.Report, "report", "", "reviewed preflight-report JSON file for staging")
	f.StringVar(&o.Evidence, "evidence", "", "reviewed retirement or exact terminal-operation evidence JSON file")
	f.StringVar(&o.Operator, "operator", "", "operator identity for the audit record")
	f.StringVar(&o.Reason, "reason", "", "reason for this operator action")
	f.StringVar(&o.Hostname, "hostname", "", "exact recovery hostname")
	f.StringVar(&o.TenantID, "tenant-id", "", "exact destination/current tenant ObjectId")
	f.StringVar(&o.ProjectID, "project-id", "", "exact destination/current project ObjectId")
	f.StringVar(&o.DomainID, "domain-id", "", "exact current native domain ObjectId")
	f.StringVar(&o.RecoveryID, "recovery-id", "", "fresh recovery challenge ObjectId")
	f.IntVar(&o.Page, "page", 1, "operator status page (1-based)")
	f.IntVar(&o.Limit, "limit", 100, "operator status page size (1-500)")
	f.BoolVar(&o.IncludeHistory, "include-history", false, "include settled operations in paginated operator status")
	f.BoolVar(&o.Apply, "apply", false, "execute the named action; omitted means database read-only dry run")
	f.BoolVar(&o.Repair, "repair", false, "allow fenced reconciliation to restore provider attachment/verification with a durable dispatch ledger")
	f.DurationVar(&o.Timeout, "timeout", 2*time.Minute, "bounded command deadline (maximum 30m)")
	if err := f.Parse(args[1:]); err != nil {
		return o, err
	}
	if o.Page < 1 || o.Page > 1000000 || o.Limit < 1 || o.Limit > 500 {
		return o, fmt.Errorf("invalid bounded operator status page")
	}
	if f.NArg() != 0 || o.Database == "" || (o.URI == "") == (o.URIEnv == "") || o.Timeout <= 0 || o.Timeout > 30*time.Minute {
		return o, fmt.Errorf("one explicit --uri-env/--uri, --database and a bounded timeout are required")
	}
	if o.TargetID == "" && o.Command != "preflight" {
		return o, fmt.Errorf("an exact --target-id is required")
	}
	if o.Repair && o.Command != "reconcile" {
		return o, fmt.Errorf("--repair applies only to reconcile")
	}
	if o.Apply {
		if o.Operator == "" || o.Reason == "" {
			return o, fmt.Errorf("--apply requires --operator and --reason")
		}
		if o.Command == "stage" && o.Report == "" {
			return o, fmt.Errorf("staging requires a reviewed --report")
		}
		if (o.Command == "fence" || o.Command == "resolve-terminal") && o.Evidence == "" {
			return o, fmt.Errorf("this action requires reviewed --evidence")
		}
		checkID := func(s string) bool { _, err := primitive.ObjectIDFromHex(s); return err == nil }
		if o.Command == "recovery-challenge" || o.Command == "resume" || o.Command == "renew-challenge" || o.Command == "exclude-import" {
			if !checkID(o.TenantID) || !checkID(o.ProjectID) {
				return o, fmt.Errorf("exact --tenant-id and --project-id are required")
			}
		}
		if o.Command == "resume" || o.Command == "renew-challenge" || o.Command == "exclude-import" {
			if !checkID(o.DomainID) {
				return o, fmt.Errorf("exact --domain-id is required")
			}
		}
		if o.Command == "recover" && !checkID(o.RecoveryID) {
			return o, fmt.Errorf("exact --recovery-id is required")
		}
		if o.Command == "recovery-challenge" && o.Hostname == "" {
			return o, fmt.Errorf("exact --hostname is required")
		}
	}
	return o, nil
}
func readJSON(path string, target interface{}) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reviewed JSON file is unavailable")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (16<<20)+1))
	if err != nil || len(raw) > 16<<20 {
		return fmt.Errorf("reviewed JSON file exceeds the supported size")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(target); err != nil {
		return fmt.Errorf("invalid reviewed JSON file")
	}
	var trailing interface{}
	if err = d.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("reviewed file must contain one JSON value")
	}
	return nil
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string) error {
	o, err := parseOptions(args)
	if err != nil {
		return err
	}
	uri := o.URI
	if o.URIEnv != "" {
		uri = os.Getenv(o.URIEnv)
	}
	if uri == "" {
		return fmt.Errorf("the explicitly selected database URI is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return fmt.Errorf("database connection configuration is invalid")
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = client.Disconnect(cleanup)
	}()
	if err = client.Ping(ctx, nil); err != nil {
		return fmt.Errorf("explicit database is unavailable")
	}
	return execute(ctx, client.Database(o.Database), o, os.Stdout)
}
func execute(ctx context.Context, db *mongo.Database, o commandOptions, output io.Writer) error {
	encode := func(value interface{}) error { return json.NewEncoder(output).Encode(value) }
	if o.Command == "preflight" {
		var input domainmigration.MigrationInput
		if err := readJSON(o.Manifest, &input); err != nil {
			return err
		}
		if o.TargetID != "" && input.Target.ID != o.TargetID {
			return fmt.Errorf("manifest target mismatch")
		}
		report, err := domainmigration.Preflight(ctx, db, input)
		if err != nil {
			return err
		}
		return encode(report)
	}
	if o.Command == "stage" {
		var report domainmigration.MigrationReport
		if err := readJSON(o.Report, &report); err != nil {
			return err
		}
		if report.Input.Target.ID != o.TargetID {
			return fmt.Errorf("report target mismatch")
		}
		if !o.Apply {
			return encode(map[string]interface{}{"dryRun": true, "action": o.Command, "report": report})
		}
		if err := domainmigration.Stage(ctx, db, report, o.Operator, o.Reason); err != nil {
			return err
		}
		return encode(map[string]interface{}{"applied": true, "action": o.Command, "targetId": o.TargetID})
	}
	if o.Command == "impact" {
		impact, err := domainmigration.CredentialImpact(ctx, db, o.TargetID)
		if err != nil {
			return err
		}
		return encode(impact)
	}
	if !o.Apply || o.Command == "status" {
		status, err := domainmigration.Status(ctx, db, o.TargetID, domainmigration.StatusOptions{Page: o.Page, Limit: o.Limit, IncludeHistory: o.IncludeHistory})
		if err != nil {
			return err
		}
		return encode(map[string]interface{}{"dryRun": !o.Apply, "action": o.Command, "repair": o.Repair, "status": status})
	}
	target, err := domainmigration.LoadTarget(ctx, db, o.TargetID)
	if err != nil {
		return err
	}
	if o.Manifest != "" {
		var input domainmigration.MigrationInput
		if err = readJSON(o.Manifest, &input); err != nil {
			return err
		}
		if input.Target.ID != o.TargetID {
			return fmt.Errorf("manifest target mismatch")
		}
		target = input.Target
	}
	provider := services.NewVercelDomainProvider(nil, func(name string) (string, error) {
		secret := os.Getenv(name)
		if secret == "" {
			return "", fmt.Errorf("provider credential is unavailable")
		}
		return secret, nil
	})
	tenant, _ := primitive.ObjectIDFromHex(o.TenantID)
	project, _ := primitive.ObjectIDFromHex(o.ProjectID)
	domain, _ := primitive.ObjectIDFromHex(o.DomainID)
	switch o.Command {
	case "fence":
		var evidence domainmigration.RetirementEvidence
		if err = readJSON(o.Evidence, &evidence); err != nil {
			return err
		}
		evidence.Operator, evidence.Reason = o.Operator, o.Reason
		err = domainmigration.Fence(ctx, db, o.TargetID, evidence)
	case "reconcile":
		err = domainmigration.Reconcile(ctx, db, target, provider, net.DefaultResolver, o.Repair, o.Operator, o.Reason)
	case "cutover":
		err = domainmigration.Cutover(ctx, db, o.TargetID, o.Operator, o.Reason)
	case "recovery-challenge":
		result, e := domainmigration.RequestRecoveryChallenge(ctx, db, target, domainmigration.RecoveryInput{Destination: models.DomainScope{TenantID: tenant, ProjectID: project}, Hostname: o.Hostname, Operator: o.Operator, Reason: o.Reason})
		if e != nil {
			return e
		}
		return encode(result)
	case "recover":
		policy, e := configs.LoadProjectDomainPolicy()
		if e != nil {
			return e
		}
		recovery, _ := primitive.ObjectIDFromHex(o.RecoveryID)
		result, e := domainmigration.Recover(ctx, db, target, policy, recovery, net.DefaultResolver, o.Operator, o.Reason)
		if e != nil {
			return e
		}
		return encode(result)
	case "resolve-terminal":
		var evidence domainmigration.TerminalEvidence
		if err = readJSON(o.Evidence, &evidence); err != nil {
			return err
		}
		evidence.Operator, evidence.Reason = o.Operator, o.Reason
		err = domainmigration.ResolveTerminalEvidence(ctx, db, o.TargetID, evidence)
	case "resume":
		err = domainmigration.ResumeQuarantined(ctx, db, target, tenant, project, domain, o.Operator, o.Reason)
	case "renew-challenge":
		policy, e := configs.LoadProjectDomainPolicy()
		if e != nil {
			return e
		}
		result, e := domainmigration.RenewMigrationChallenge(ctx, db, target, models.DomainScope{TenantID: tenant, ProjectID: project}, domain, policy, o.Operator, o.Reason)
		if e != nil {
			return e
		}
		return encode(result)
	case "exclude-import":
		err = domainmigration.ExcludeRemovedImport(ctx, db, target, models.DomainScope{TenantID: tenant, ProjectID: project}, domain, provider, o.Operator, o.Reason)
	default:
		return fmt.Errorf("command does not support apply")
	}
	if err != nil {
		return err
	}
	return encode(map[string]interface{}{"applied": true, "action": o.Command, "targetId": o.TargetID})
}
