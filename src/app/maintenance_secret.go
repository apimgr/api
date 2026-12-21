package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	appmode "github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/pgp"
	"golang.org/x/term"
)

// manualRotationSecrets maps the secret names that AI.md PART 11 allows to be
// rotated by hand to the audit event each rotation records. cookie_signing_key
// and csrf_token_secret are auto-rotated only and are rejected here.
var manualRotationSecrets = map[string]string{
	database.SecretInstallationSecret: "security.installation_secret_rotated",
	"encryption_key":                  "security.encryption_key_rotated",
}

var errSensitiveOperationUnauthorized = errors.New("sensitive operation authorization failed")
var errSensitiveOperationIO = errors.New("sensitive operation authorization I/O failed")

func maintenanceDiagnostic(key string, values map[string]string) {
	fmt.Fprint(os.Stderr, i18n.TranslateFormat(appmode.GetLang(), "cli."+key, values))
}

func maintenanceDiagnosticCode(err error) int {
	if errors.Is(err, errSensitiveOperationUnauthorized) {
		return exNoPerm
	}
	if errors.Is(err, errSensitiveOperationIO) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		return ioFailureExitCode(err)
	}
	return 1
}

// handleSecretCommand implements `--maintenance secret rotate <name>`, the
// only supported path for manual secret rotation (AI.md PART 11: there is no
// web UI and no admin API route). Authorization follows PART 5's sensitive
// operations flow: root, or a re-prompt for the operator token.
func handleSecretCommand(args []string, binaryName string) {
	if len(args) == 1 && (strings.EqualFold(args[0], "help") || strings.EqualFold(args[0], "--help")) {
		printSecretHelp(binaryName)
		return
	}
	if len(args) < 2 || strings.ToLower(args[0]) != "rotate" {
		maintenanceDiagnostic("maintenance_usage", map[string]string{"usage": binaryName + " --maintenance secret rotate <name>"})
		os.Exit(exUsage)
	}

	name := strings.ToLower(args[1])
	event, ok := manualRotationSecrets[name]
	if !ok {
		usage := binaryName + " --maintenance secret rotate {installation_secret|encryption_key}"
		switch name {
		case database.SecretCookieSigningKey, database.SecretCSRFTokenSecret:
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "rotate secret", "error": name + " is rotated automatically and cannot be rotated by hand; usage: " + usage})
		default:
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "rotate secret", "error": "unknown secret: " + name + "; usage: " + usage})
		}
		os.Exit(exUsage)
	}

	cfg, err := config.Load(nil)
	if err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "load configuration", "error": err.Error()})
		os.Exit(exConfig)
	}

	actor, err := authorizeSensitiveOperation(cfg)
	if err != nil {
		maintenanceDiagnostic("maintenance_authorization_failed", map[string]string{"error": err.Error()})
		os.Exit(maintenanceDiagnosticCode(err))
	}

	if !confirmSecretRotation(name) {
		cprintln("Aborted; no secret was rotated.")
		os.Exit(0)
	}

	if err := database.InitDatabase(cfg.Server.Database, paths.DataDir()); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "initialize database", "error": err.Error()})
		os.Exit(exUnavailable)
	}
	defer func() { _ = database.Close() }()

	ctx := context.Background()
	if err := database.EnsureAppSecrets(ctx); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "initialize project secrets", "error": err.Error()})
		os.Exit(exUnavailable)
	}
	if err := resumeEncryptionKeyRotation(ctx, cfg); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "resume encryption-key rotation", "error": err.Error()})
		os.Exit(exUnavailable)
	}
	if name == database.SecretInstallationSecret {
		if err := pgp.RotateInstallationSecret(ctx); err != nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "rotate " + name, "error": err.Error()})
			os.Exit(1)
		}
		cprintln("✅ installation_secret rotated; the previous value stays valid for 7 days")
	} else {
		currentKey, err := decodeAtRestKey(cfg.Server.Security.EncryptionKey)
		if err != nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "read encryption key", "error": err.Error()})
			os.Exit(exConfig)
		}
		if _, err := database.LoadPreviousEncryptionKey(ctx, currentKey, time.Now().UTC()); err == nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "rotate encryption key", "error": "the previous-key grace period is active; retry after it expires"})
			os.Exit(exUnavailable)
		} else if !errors.Is(err, database.ErrSecretNotFound) {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "check encryption-key rotation state", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		if err := config.RotateEncryptionKey(cfg, func(previousKey, nextKey []byte, until time.Time) error {
			if err := database.StorePendingEncryptionKey(ctx, previousKey, nextKey, until); err != nil {
				return err
			}
			return database.StorePreviousEncryptionKey(ctx, previousKey, nextKey, until)
		}); err != nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "rotate " + name, "error": err.Error()})
			os.Exit(1)
		}
		if err := database.DeletePendingEncryptionKey(ctx); err != nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "clear pending encryption-key rotation state", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		if err := resumeEncryptionKeyRotation(ctx, cfg); err != nil {
			maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "finish dependent data migration", "error": err.Error()})
			os.Exit(exUnavailable)
		}
		cprintln("✅ encryption_key rotated; the previous key stays valid for 30 days")
	}

	if err := database.WriteAuditEventWithSource(ctx, event, actor, "", "cli", map[string]any{
		"secret": name,
	}); err != nil {
		maintenanceDiagnostic("maintenance_warning", map[string]string{"operation": "record secret rotation audit entry", "error": err.Error()})
	}
}

// authorizeSensitiveOperation authorizes a sensitive maintenance operation.
// Running as root is sufficient; otherwise the operator token is re-prompted
// and compared in constant time against the configured server.token.
func authorizeSensitiveOperation(cfg *config.ServerConfig) (string, error) {
	return authorizeSensitiveOperationWithWriter(cfg, os.Stdout)
}

func authorizeSensitiveOperationWithWriter(cfg *config.ServerConfig, writer io.Writer) (string, error) {
	if os.Geteuid() == 0 {
		return "root", nil
	}
	if cfg.Server.Token == "" {
		return "", fmt.Errorf("%w: server.token is not set; run this command as root", errSensitiveOperationUnauthorized)
	}

	if _, err := fmt.Fprint(writer, i18n.Translate(appmode.GetLang(), "cli.secret_operator_token_prompt")); err != nil {
		return "", fmt.Errorf("%w: failed to write the operator token prompt: %w", errSensitiveOperationIO, err)
	}
	entered, err := term.ReadPassword(int(os.Stdin.Fd()))
	if _, writeErr := fmt.Fprintln(writer); writeErr != nil {
		return "", fmt.Errorf("%w: failed to finish the operator token prompt: %w", errSensitiveOperationIO, writeErr)
	}
	if err != nil {
		return "", fmt.Errorf("%w: failed to read the operator token: %w", errSensitiveOperationIO, err)
	}

	supplied := sha256.Sum256([]byte(strings.TrimSpace(string(entered))))
	expected := sha256.Sum256([]byte(cfg.Server.Token))
	if subtle.ConstantTimeCompare(supplied[:], expected[:]) != 1 {
		return "", fmt.Errorf("%w: operator token rejected", errSensitiveOperationUnauthorized)
	}
	return "operator", nil
}

// confirmSecretRotation requires the operator to type the secret name back,
// since rotation is irreversible for anything already past its grace window.
func confirmSecretRotation(name string) bool {
	if err := writeCLIOutput(os.Stdout, i18n.TranslateFormat(appmode.GetLang(), "cli.secret_confirmation_prompt", map[string]string{"name": name})); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "write secret confirmation prompt", "error": err.Error()})
		os.Exit(ioFailureExitCode(err))
	}
	var typed string
	if _, err := fmt.Scanln(&typed); err != nil {
		return false
	}
	return strings.TrimSpace(typed) == name
}

// printSecretHelp documents the secret subcommand surface.
func printSecretHelp(binaryName string) {
	if err := writeCLIOutput(os.Stdout, i18n.TranslateFormat(appmode.GetLang(), "cli.secret_help", map[string]string{"binary_name": binaryName})); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "write secret help", "error": err.Error()})
		os.Exit(ioFailureExitCode(err))
	}
	if err := writeCLIOutput(os.Stdout, i18n.Translate(appmode.GetLang(), "cli.maintenance_exit_codes")); err != nil {
		maintenanceDiagnostic("maintenance_error", map[string]string{"operation": "write secret exit codes", "error": err.Error()})
		os.Exit(ioFailureExitCode(err))
	}
}
