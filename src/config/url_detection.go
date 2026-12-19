package config

import (
	"fmt"
	"strings"
	"time"
)

// URLDetectionConfig controls request-time URL and host learning.
type URLDetectionConfig struct {
	Learning     bool   `yaml:"learning"`
	MinSamples   int    `yaml:"min_samples"`
	SampleWindow string `yaml:"sample_window"`
	LogChanges   bool   `yaml:"log_changes"`
	LiveReload   bool   `yaml:"live_reload"`
}

// DefaultURLDetectionConfig returns the documented URL learning settings.
func DefaultURLDetectionConfig() URLDetectionConfig {
	return URLDetectionConfig{
		Learning:     true,
		MinSamples:   3,
		SampleWindow: "5m",
		LogChanges:   true,
		LiveReload:   true,
	}
}

// Normalized applies documented defaults and bounds to URL learning settings.
func (c URLDetectionConfig) Normalized() (URLDetectionConfig, []string) {
	defaults := DefaultURLDetectionConfig()
	var warnings []string
	if c.MinSamples < 1 || c.MinSamples > 1000 {
		warnings = append(warnings, "url_detection.min_samples is outside 1..1000; using 3")
		c.MinSamples = defaults.MinSamples
	}
	window := strings.TrimSpace(c.SampleWindow)
	duration, err := time.ParseDuration(window)
	if window == "" || err != nil || duration < time.Minute || duration > 24*time.Hour {
		warnings = append(warnings, "url_detection.sample_window is outside 1m..24h or invalid; using 5m")
		c.SampleWindow = defaults.SampleWindow
	} else {
		c.SampleWindow = duration.String()
	}
	return c, warnings
}

// SampleWindowDuration parses a normalized sample window.
func (c URLDetectionConfig) SampleWindowDuration() time.Duration {
	duration, err := time.ParseDuration(c.SampleWindow)
	if err != nil || duration < time.Minute || duration > 24*time.Hour {
		return 5 * time.Minute
	}
	return duration
}

// Validate ensures the normalized settings remain within their contract.
func (c URLDetectionConfig) Validate() error {
	if c.MinSamples < 1 || c.MinSamples > 1000 {
		return fmt.Errorf("url_detection.min_samples is outside 1..1000")
	}
	window, err := time.ParseDuration(c.SampleWindow)
	if err != nil || window < time.Minute || window > 24*time.Hour {
		return fmt.Errorf("url_detection.sample_window is outside 1m..24h or invalid")
	}
	return nil
}
