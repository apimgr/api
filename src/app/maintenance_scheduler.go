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
	"github.com/apimgr/api/src/email"
	appmode "github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/scheduler"
	"github.com/apimgr/api/src/server"
)

func handleSchedulerMaintenance(args []string, binaryName string) int {
	if len(args) == 0 || strings.EqualFold(args[0], "help") || args[0] == "--help" || args[0] == "-h" {
		return printSchedulerHelp(binaryName)
	}
	if len(args) == 2 && args[1] == "--help" {
		return printSchedulerHelp(binaryName)
	}

	cfg, err := config.Load(nil)
	if err != nil {
		schedulerDiagnostic("scheduler_config_load_failed", map[string]string{"error": err.Error()})
		return exConfig
	}
	if _, err := authorizeSensitiveOperationWithWriter(cfg, os.Stderr); err != nil {
		schedulerDiagnostic("scheduler_authorization_failed", map[string]string{"error": err.Error()})
		return exNoPerm
	}
	if err := database.InitDatabase(cfg.Server.Database, paths.DataDir()); err != nil {
		schedulerDiagnostic("scheduler_database_unavailable", map[string]string{"error": err.Error()})
		return exUnavailable
	}
	defer func() { _ = database.Close() }()
	if err := database.ConfigureAuditFile(cfg.Server.Logs.Audit); err != nil {
		schedulerDiagnostic("scheduler_audit_setup_failed", map[string]string{"error": err.Error()})
		return ioFailureExitCode(err)
	}
	if err := server.InitLoggerForConfig(cfg); err != nil {
		schedulerDiagnostic("scheduler_logging_setup_failed", map[string]string{"error": err.Error()})
		return ioFailureExitCode(err)
	}
	config.Set(cfg)

	initCLINotifier()
	options := scheduler.SchedulerOptionsFromConfig(cfg.Server.Scheduler)
	options.Version = Version
	options.BuildEpoch = buildEpoch()
	if notifier := email.DefaultNotifier(); notifier != nil {
		options.Notifier = notifier
		options.NotifyTo = notifier.Recipients()
	}
	sched := scheduler.NewWithOptions(options)
	sched.RegisterDefaultTasks()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	switch strings.ToLower(args[0]) {
	case "list":
		if len(args) != 1 {
			return schedulerUsage(binaryName)
		}
		if _, err := fmt.Fprintf(os.Stdout, "%-22s %-22s %-24s %-10s %-12s %-20s\n", "TASK", "SCHEDULE", "LAST RUN", "STATUS", "NEXT RUN", "RUNS/FAILURES"); err != nil {
			return schedulerOutputFailure(err)
		}
		for _, task := range sched.ListTasks() {
			lastRun, nextRun := "-", "-"
			if !task.LastRun.IsZero() {
				lastRun = task.LastRun.Local().Format("2006-01-02 15:04")
			}
			if !task.NextRun.IsZero() {
				nextRun = task.NextRun.Local().Format("2006-01-02 15:04")
			}
			status := task.LastStatus
			if status == "" {
				status = "pending"
			}
			if !task.Enabled {
				status = "disabled"
			}
			if _, err := fmt.Fprintf(os.Stdout, "%-22s %-22s %-24s %-10s %-20s %d/%d\n", task.ID, task.Schedule, lastRun, status, nextRun, task.RunCount, task.FailCount); err != nil {
				return schedulerOutputFailure(err)
			}
		}
		return 0

	case "show":
		if len(args) != 2 {
			return schedulerUsage(binaryName)
		}
		task, err := sched.ShowTask(args[1])
		if err != nil {
			return schedulerTaskFailure(args[1], err)
		}
		lastRun, nextRun := "-", "-"
		if !task.LastRun.IsZero() {
			lastRun = task.LastRun.Local().Format(time.RFC3339)
		}
		if !task.NextRun.IsZero() {
			nextRun = task.NextRun.Local().Format(time.RFC3339)
		}
		if _, err := fmt.Fprintf(os.Stdout, "Task: %s\nName: %s\nEnabled: %t\nSkippable: %t\nSchedule: %s\nLast run: %s\nLast status: %s\nLast error: %s\nNext run: %s\nSuccessful runs: %d\nFailed runs: %d\nRunning: %t\n",
			task.ID, task.Name, task.Enabled, task.Skippable, task.Schedule, lastRun, task.LastStatus, task.LastError, nextRun, task.RunCount, task.FailCount, task.Running); err != nil {
			return schedulerOutputFailure(err)
		}
		return 0

	case "history":
		if len(args) != 2 {
			return schedulerUsage(binaryName)
		}
		if _, err := sched.ShowTask(args[1]); err != nil {
			return schedulerTaskFailure(args[1], err)
		}
		entries, err := sched.TaskHistory(args[1], 50)
		if err != nil {
			schedulerDiagnostic("scheduler_history_failed", map[string]string{"error": err.Error()})
			return exUnavailable
		}
		if _, err := fmt.Fprintf(os.Stdout, "%-22s %-22s %-10s %-12s %s\n", "STARTED", "FINISHED", "STATUS", "DURATION", "ERROR"); err != nil {
			return schedulerOutputFailure(err)
		}
		for _, entry := range entries {
			if _, err := fmt.Fprintf(os.Stdout, "%-22s %-22s %-10s %-12s %s\n", entry.StartedAt.Local().Format("2006-01-02 15:04:05"), entry.FinishedAt.Local().Format("2006-01-02 15:04:05"), entry.Status, time.Duration(entry.DurationMS)*time.Millisecond, entry.Error); err != nil {
				return schedulerOutputFailure(err)
			}
		}
		return 0

	case "run":
		if len(args) != 2 {
			return schedulerUsage(binaryName)
		}
		task, err := sched.ShowTask(args[1])
		if err != nil {
			return schedulerTaskFailure(args[1], err)
		}
		if err := database.WriteAuditEventWithSource(ctx, "scheduler.task_manual_run", "operator", "", "cli", map[string]any{"task_name": task.Name, "task_id": task.ID, "source": "cli"}); err != nil {
			schedulerDiagnostic("scheduler_audit_failed", map[string]string{"error": err.Error()})
			return exUnavailable
		}
		if err := sched.RunTaskByID(task.ID); err != nil {
			schedulerDiagnostic("scheduler_task_run_failed", map[string]string{"task": task.ID, "error": err.Error()})
			if errors.Is(err, scheduler.ErrUnknownTask) {
				return exNoInput
			}
			return 1
		}
		if _, err := fmt.Fprintf(os.Stdout, "Task %s completed successfully\n", task.ID); err != nil {
			return schedulerOutputFailure(err)
		}
		return 0

	case "enable", "disable":
		if len(args) != 2 {
			return schedulerUsage(binaryName)
		}
		task, err := sched.ShowTask(args[1])
		if err != nil {
			return schedulerTaskFailure(args[1], err)
		}
		enabled := strings.EqualFold(args[0], "enable")
		if task.Enabled == enabled {
			state := "disabled"
			if enabled {
				state = "enabled"
			}
			if _, err := fmt.Fprintf(os.Stdout, "Task %s is already %s\n", task.ID, state); err != nil {
				return schedulerOutputFailure(err)
			}
			return 0
		}
		if !enabled && !task.Skippable {
			schedulerDiagnostic("scheduler_task_required", map[string]string{"task": task.ID})
			return exNoPerm
		}
		if cfg.Server.Scheduler.Tasks == nil {
			cfg.Server.Scheduler.Tasks = make(map[string]config.SchedulerTaskConfig)
		}
		taskConfig := cfg.Server.Scheduler.Tasks[task.ID]
		taskConfig.Enabled = config.NewOptionalBool(enabled)
		cfg.Server.Scheduler.Tasks[task.ID] = taskConfig
		if err := config.Save(cfg); err != nil {
			schedulerDiagnostic("scheduler_config_save_failed", map[string]string{"error": err.Error()})
			return ioFailureExitCode(err)
		}
		if err := sched.SetTaskEnabled(task.ID, enabled); err != nil {
			schedulerDiagnostic("scheduler_task_update_failed", map[string]string{"error": err.Error()})
			if errors.Is(err, scheduler.ErrUnknownTask) {
				return exNoInput
			}
			if errors.Is(err, scheduler.ErrTaskRequired) {
				return exNoPerm
			}
			return 1
		}
		event := "scheduler.task_disabled"
		if enabled {
			event = "scheduler.task_enabled"
		}
		if err := database.WriteAuditEventWithSource(ctx, event, "operator", "", "cli", map[string]any{
			"task_name": task.Name, "task_id": task.ID, "source": "cli", "old_enabled": task.Enabled, "new_enabled": enabled,
		}); err != nil {
			schedulerDiagnostic("scheduler_audit_failed", map[string]string{"error": err.Error()})
			return exUnavailable
		}
		if _, err := fmt.Fprintf(os.Stdout, "Task %s %s\n", task.ID, args[0]); err != nil {
			return schedulerOutputFailure(err)
		}
		return 0

	default:
		return schedulerUsage(binaryName)
	}
}

func schedulerUsage(binaryName string) int {
	schedulerDiagnostic("scheduler_usage", map[string]string{"binary_name": binaryName})
	return exUsage
}

func schedulerDiagnostic(key string, values map[string]string) {
	fmt.Fprint(os.Stderr, i18n.TranslateFormat(appmode.GetLang(), "cli."+key, values))
}

func schedulerTaskFailure(taskID string, err error) int {
	if errors.Is(err, scheduler.ErrUnknownTask) {
		schedulerDiagnostic("scheduler_task_not_found", map[string]string{"task": taskID})
		return exNoInput
	}
	schedulerDiagnostic("scheduler_task_lookup_failed", map[string]string{"task": taskID, "error": err.Error()})
	return 1
}

func schedulerOutputFailure(err error) int {
	schedulerDiagnostic("scheduler_output_failed", map[string]string{"error": err.Error()})
	return ioFailureExitCode(err)
}

func printSchedulerHelp(binaryName string) int {
	if _, err := fmt.Fprint(os.Stdout, i18n.TranslateFormat(appmode.GetLang(), "cli.scheduler_help", map[string]string{"binary_name": binaryName})); err != nil {
		return schedulerOutputFailure(err)
	}
	if _, err := fmt.Fprint(os.Stdout, i18n.Translate(appmode.GetLang(), "cli.scheduler_exit_codes")); err != nil {
		return schedulerOutputFailure(err)
	}
	return 0
}
