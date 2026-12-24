package logging

import (
	"io"
	"log"
	"os"
	"sync"
)

// ConsoleMu serializes complete console messages, including the startup banner.
var ConsoleMu sync.Mutex

type consoleWriter struct {
	writer io.Writer
}

func (w consoleWriter) Write(p []byte) (int, error) {
	ConsoleMu.Lock()
	defer ConsoleMu.Unlock()
	return w.writer.Write(p)
}

// ConfigureConsole makes standard log output use the shared console lock.
func ConfigureConsole() {
	log.SetOutput(consoleWriter{writer: os.Stderr})
}

// LogfLocked writes a standard timestamped line while the caller holds ConsoleMu.
func LogfLocked(format string, args ...any) {
	logger := log.New(os.Stderr, "", log.LstdFlags)
	logger.Printf(format, args...)
}
