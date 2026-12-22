package app

import (
	"os"
	"os/exec"
	"testing"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/mode"
	"github.com/stretchr/testify/require"
)

func TestTorResponseAddressPrefersCanonicalField(t *testing.T) {
	require.Equal(t, "canonical.onion", torResponseAddress(map[string]interface{}{
		"address":       "legacy.onion",
		"onion_address": "canonical.onion",
	}))
	require.Equal(t, "legacy.onion", torResponseAddress(map[string]interface{}{"address": "legacy.onion"}))
}

func TestNeedsInternalLoopbackListener(t *testing.T) {
	for _, test := range []struct {
		address string
		want    bool
	}{
		{address: "0.0.0.0", want: false},
		{address: "::", want: false},
		{address: "127.0.0.1", want: false},
		{address: "::1", want: false},
		{address: "192.0.2.10", want: true},
		{address: "[2001:db8::1]", want: true},
	} {
		require.Equal(t, test.want, needsInternalLoopbackListener(test.address), test.address)
	}
}

func TestTorControlPortUsesFirstConfiguredPort(t *testing.T) {
	require.Equal(t, "8080", torControlPort("8080,8443"))
	require.Equal(t, "443", torControlPort("443"))
}

func TestTorEnglishFailureMessagesMatchContract(t *testing.T) {
	previous := mode.GetLang()
	mode.SetLang("en")
	t.Cleanup(func() { mode.SetLang(previous) })

	require.Equal(t, "Error: no running server detected — start the server first\n", i18n.Translate("en", "cli.tor.no_server"))
	require.Equal(t, "Error: the operator token was rejected\n", i18n.Translate("en", "cli.tor.token_rejected"))
}

func TestTorNoServerExitContract(t *testing.T) {
	const childVariable = "APIMGR_TEST_TOR_NO_SERVER_CHILD"
	if os.Getenv(childVariable) == "1" {
		mode.SetLang("en")
		requireRunningServer(false)
		return
	}
	command := exec.Command(os.Args[0], "-test.run=^TestTorNoServerExitContract$")
	command.Env = append(os.Environ(), childVariable+"=1")
	output, err := command.CombinedOutput()
	var exitError *exec.ExitError
	require.ErrorAs(t, err, &exitError)
	require.Equal(t, exUnavailable, exitError.ExitCode())
	require.Equal(t, "Error: no running server detected — start the server first\n", string(output))
}

func TestTorConfirmationAcceptsLocalizedYesValues(t *testing.T) {
	for _, test := range []struct {
		language string
		answer   string
	}{
		{language: "en", answer: "yes"},
		{language: "de", answer: "j"},
		{language: "es", answer: "sí"},
		{language: "fr", answer: "oui"},
		{language: "it", answer: "sì"},
		{language: "ja", answer: "はい"},
		{language: "zh", answer: "是"},
		{language: "ar", answer: "نعم"},
	} {
		require.Truef(t, torConfirmationAccepted(test.language, test.answer), "language %s", test.language)
	}
	require.False(t, torConfirmationAccepted("en", "no"))
}
