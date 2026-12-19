package database

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerStateReadWriteAndUpdate(t *testing.T) {
	requestStatsTestDB(t)
	ctx := context.Background()

	value, err := GetServerState(ctx, "url_detection.proxy_scheme")
	require.NoError(t, err)
	require.Empty(t, value)

	require.NoError(t, SetServerState(ctx, "url_detection.proxy_scheme", "https"))
	value, err = GetServerState(ctx, "url_detection.proxy_scheme")
	require.NoError(t, err)
	require.Equal(t, "https", value)

	require.NoError(t, SetServerState(ctx, "url_detection.proxy_scheme", "http"))
	value, err = GetServerState(ctx, "url_detection.proxy_scheme")
	require.NoError(t, err)
	require.Equal(t, "http", value)
}
