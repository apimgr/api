package app

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/apimgr/api/src/mode"
)

type failingShellCommandWriter struct {
	err error
}

func TestShellCommandOutputFailureIsLocalized(t *testing.T) {
	previous := mode.GetLang()
	mode.SetLang("es")
	t.Cleanup(func() { mode.SetLang(previous) })

	var stderr bytes.Buffer
	code := handleShellCommandWithIO("init", "bash", "api", failingShellCommandWriter{err: errors.New("closed pipe")}, &stderr)
	require.Equal(t, exIOErr, code)
	require.Equal(t, "Error: no se puede escribir en la salida estándar: closed pipe\n", stderr.String())
}

func (w failingShellCommandWriter) Write([]byte) (int, error) {
	return 0, w.err
}

type shortShellCommandWriter struct{}

func (shortShellCommandWriter) Write([]byte) (int, error) {
	return 0, nil
}

func TestShellCommandOutputFailuresReturnIOError(t *testing.T) {
	writeErr := errors.New("closed pipe")
	for _, action := range []string{"help", "completions", "init"} {
		t.Run(action, func(t *testing.T) {
			var stderr bytes.Buffer
			code := handleShellCommandWithIO(action, "bash", "api", failingShellCommandWriter{err: writeErr}, &stderr)
			require.Equal(t, exIOErr, code)
			require.Equal(t, "Error: cannot write to standard output: closed pipe\n", stderr.String())
		})
	}

	t.Run("short write", func(t *testing.T) {
		var stderr bytes.Buffer
		code := handleShellCommandWithIO("init", "bash", "api", shortShellCommandWriter{}, &stderr)
		require.Equal(t, exIOErr, code)
		require.Equal(t, "Error: cannot write to standard output: short write\n", stderr.String())
	})
}
