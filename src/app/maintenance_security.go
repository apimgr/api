package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	appmode "github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/server"
)

var errSecurityInputInvalid = errors.New("invalid security input")

func handleSecurityMaintenance(args []string, binaryName string) {
	if len(args) == 0 {
		securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security {list|show|export|update}"})
		os.Exit(exUsage)
	}
	if args[0] == "help" || args[0] == "--help" {
		printSecurityMaintenanceHelp(binaryName)
		return
	}
	cfg, err := config.Load(nil)
	if err != nil {
		securityDiagnostic("maintenance_error", map[string]string{"operation": "load configuration", "error": err.Error()})
		os.Exit(exConfig)
	}
	actor, err := authorizeSensitiveOperation(cfg)
	if err != nil {
		securityDiagnostic("maintenance_authorization_failed", map[string]string{"error": err.Error()})
		os.Exit(exNoPerm)
	}
	if err := database.InitDatabase(cfg.Server.Database, paths.DataDir()); err != nil {
		securityDiagnostic("maintenance_error", map[string]string{"operation": "initialize database", "error": err.Error()})
		os.Exit(exUnavailable)
	}
	defer func() { _ = database.Close() }()
	if err := server.InitLoggerForConfig(cfg); err != nil {
		securityDiagnostic("maintenance_error", map[string]string{"operation": "initialize security log", "error": err.Error()})
		os.Exit(ioFailureExitCode(err))
	}

	ctx := context.Background()
	switch strings.ToLower(args[0]) {
	case "list":
		status, err := parseSecurityListArgs(args[1:])
		if err != nil {
			securityDiagnostic("maintenance_error", map[string]string{"operation": "parse security arguments", "error": err.Error()})
			os.Exit(exUsage)
		}
		reports, err := database.ListSecurityReports(ctx, status)
		if err != nil {
			if strings.Contains(err.Error(), "invalid status") {
				securityDiagnostic("maintenance_error", map[string]string{"operation": "validate security report status", "error": status})
				os.Exit(exDataErr)
			}
			securityDiagnostic("maintenance_error", map[string]string{"operation": "list security reports", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		cprintf("%-23s %-12s %-15s %-24s %-20s %-20s\n", "TRACKING ID", "STATUS", "SEVERITY", "COMPONENT", "CREATED", "UPDATED")
		for _, report := range reports {
			cprintf("%-23s %-12s %-15s %-24s %-20s %-20s\n", report.TrackingID, report.Status, report.Severity, report.Component, report.CreatedAt, report.UpdatedAt)
		}
	case "show":
		if len(args) != 2 {
			securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security show TRACKING_ID"})
			os.Exit(exUsage)
		}
		report, err := database.GetSecurityReport(ctx, args[1])
		if err != nil {
			if errors.Is(err, database.ErrSecurityReportNotFound) {
				securityDiagnostic("maintenance_not_found", map[string]string{"resource": "security report"})
				os.Exit(exNoInput)
			}
			securityDiagnostic("maintenance_error", map[string]string{"operation": "read security report", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		cprintf("Tracking ID: %s\nStatus: %s\nSeverity: %s\nComponent: %s\nCredit: %s\nCVE requested: %t\nCreated: %s\nUpdated: %s\nClosed: %s\nResearcher comment: %s\nDisclosure date: %s\n",
			report.TrackingID, report.Status, report.Severity, report.Component, report.CreditPref, report.CVERequested, report.CreatedAt, report.UpdatedAt, report.ClosedAt, report.ResearcherComment, report.DisclosureDate)
		cprintln("Report content is not displayed. Read the encrypted maintainer notification or export its ciphertext.")
	case "export":
		if len(args) != 2 && len(args) != 4 {
			securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security export TRACKING_ID [--output FILE]"})
			os.Exit(exUsage)
		}
		output := args[1] + ".asc"
		if len(args) == 4 {
			if args[2] != "--output" || strings.TrimSpace(args[3]) == "" {
				securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security export TRACKING_ID --output FILE"})
				os.Exit(exUsage)
			}
			output = args[3]
		}
		body, algorithm, err := database.GetSecurityReportEncryptedBody(ctx, args[1])
		if err != nil {
			if errors.Is(err, database.ErrSecurityReportNotFound) {
				securityDiagnostic("maintenance_not_found", map[string]string{"resource": "security report"})
				os.Exit(exNoInput)
			}
			securityDiagnostic("maintenance_error", map[string]string{"operation": "read security report", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		if output == "-" {
			if _, err := os.Stdout.Write(body); err != nil {
				securityDiagnostic("maintenance_error", map[string]string{"operation": "write encrypted report", "error": err.Error()})
				os.Exit(ioFailureExitCode(err))
			}
		} else {
			file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				securityDiagnostic("maintenance_error", map[string]string{"operation": "create encrypted report file", "error": err.Error()})
				os.Exit(ioFailureExitCode(err))
			}
			if _, err = file.Write(body); err == nil {
				err = file.Sync()
			}
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(output)
				securityDiagnostic("maintenance_error", map[string]string{"operation": "write encrypted report", "error": err.Error()})
				os.Exit(ioFailureExitCode(err))
			}
		}
		if logger := server.GetLogger(); logger != nil {
			logger.LogSecurity("security.report_exported", "local", map[string]interface{}{"tracking_id": args[1], "algorithm": algorithm, "actor": actor})
		}
		if output == "-" {
			return
		}
		cprintf("✅ Encrypted security report exported to %s\n", output)
	case "update":
		if len(args) < 2 {
			securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security update TRACKING_ID [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity LEVEL]"})
			os.Exit(exUsage)
		}
		update, err := parseSecurityUpdateArgs(args[2:])
		if err != nil {
			securityDiagnostic("maintenance_error", map[string]string{"operation": "parse security update arguments", "error": err.Error()})
			if errors.Is(err, errSecurityInputInvalid) {
				os.Exit(exDataErr)
			}
			os.Exit(exUsage)
		}
		if update.Status == "" && update.Comment == "" && update.DisclosureDate == "" && update.Severity == "" {
			securityDiagnostic("maintenance_error", map[string]string{"operation": "validate security update", "error": "at least one update field is required"})
			os.Exit(exUsage)
		}
		before, err := database.GetSecurityReport(ctx, args[1])
		if err != nil {
			if errors.Is(err, database.ErrSecurityReportNotFound) {
				securityDiagnostic("maintenance_not_found", map[string]string{"resource": "security report"})
				os.Exit(exNoInput)
			}
			securityDiagnostic("maintenance_error", map[string]string{"operation": "read security report", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		after, err := database.UpdateSecurityReport(ctx, args[1], update, time.Now().UTC())
		if err != nil {
			if errors.Is(err, database.ErrSecurityReportNotFound) {
				securityDiagnostic("maintenance_not_found", map[string]string{"resource": "security report"})
				os.Exit(exNoInput)
			}
			if strings.Contains(err.Error(), "invalid status") || strings.Contains(err.Error(), "invalid severity") || strings.Contains(err.Error(), "exceeds 2000") || strings.Contains(err.Error(), "cannot move") {
				securityDiagnostic("maintenance_error", map[string]string{"operation": "validate security update", "error": err.Error()})
				os.Exit(exDataErr)
			}
			securityDiagnostic("maintenance_error", map[string]string{"operation": "update security report", "error": err.Error()})
			os.Exit(1)
		}
		if logger := server.GetLogger(); logger != nil {
			logger.LogSecurity("security.report_updated", "local", map[string]interface{}{
				"tracking_id": args[1], "actor": actor, "old_status": before.Status, "new_status": after.Status,
			})
		}
		if before.Status != after.Status {
			if sent, notifyErr := server.SendSecurityStatusNotification(cfg, ctx, after.TrackingID, after); notifyErr != nil {
				securityDiagnostic("maintenance_warning", map[string]string{"operation": "send researcher notification", "error": notifyErr.Error()})
			} else if sent {
				cprintln("📧 Researcher status notification sent")
			}
		}
		cprintf("✅ Security report %s updated (%s → %s)\n", after.TrackingID, before.Status, after.Status)
	default:
		securityDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance security {list|show|export|update}"})
		os.Exit(exUsage)
	}
}

func securityDiagnostic(key string, values map[string]string) {
	fmt.Fprint(os.Stderr, i18n.TranslateFormat(appmode.GetLang(), "cli."+key, values))
}

func parseSecurityListArgs(args []string) (string, error) {
	status := ""
	for i := 0; i < len(args); i++ {
		if args[i] != "--status" || i+1 >= len(args) || status != "" {
			return "", fmt.Errorf("unexpected or incomplete list option %q", args[i])
		}
		status = strings.ToLower(args[i+1])
		i++
	}
	return status, nil
}

func parseSecurityUpdateArgs(args []string) (database.SecurityReportUpdate, error) {
	var update database.SecurityReportUpdate
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			return update, fmt.Errorf("missing value for %s", args[i])
		}
		value := args[i+1]
		switch args[i] {
		case "--status":
			update.Status = strings.ToLower(value)
		case "--comment":
			update.Comment = value
		case "--disclosure-date":
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return update, fmt.Errorf("%w: disclosure date must use YYYY-MM-DD", errSecurityInputInvalid)
			}
			update.DisclosureDate = value
		case "--severity":
			update.Severity = strings.ToLower(value)
		default:
			return update, fmt.Errorf("unknown option %q", args[i])
		}
		i++
	}
	return update, nil
}

func printSecurityMaintenanceHelp(binaryName string) {
	cprintf("Security report maintenance\n\n  %s --maintenance security list [--status STATUS]\n  %s --maintenance security show TRACKING_ID\n  %s --maintenance security export TRACKING_ID [--output FILE]\n  %s --maintenance security update TRACKING_ID [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity LEVEL]\n",
		binaryName, binaryName, binaryName, binaryName)
}
