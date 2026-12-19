package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestURLDetectionNormalization(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		got, warnings := (URLDetectionConfig{}).Normalized()
		require.Equal(t, 3, got.MinSamples)
		require.Equal(t, "5m", got.SampleWindow)
		require.Len(t, warnings, 2)
	})
	t.Run("out of range and invalid values use defaults", func(t *testing.T) {
		got, warnings := (URLDetectionConfig{MinSamples: 1001, SampleWindow: "30s"}).Normalized()
		require.Equal(t, 3, got.MinSamples)
		require.Equal(t, "5m", got.SampleWindow)
		require.Len(t, warnings, 2)
	})
	t.Run("valid boundaries are retained", func(t *testing.T) {
		got, warnings := (URLDetectionConfig{MinSamples: 1, SampleWindow: "24h"}).Normalized()
		require.Empty(t, warnings)
		require.Equal(t, 1, got.MinSamples)
		require.Equal(t, "24h0m0s", got.SampleWindow)
	})
}
