package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const platformLimitEnv = "CUDLY_PLATFORM_MAX_RESPONSE_BYTES"

func platformPlanPadded(size int) string {
	return platformPlanFixture + strings.Repeat(" ", size-len(platformPlanFixture))
}

func TestPlatformResponseLimitDefaultBoundary(t *testing.T) {
	platformPlanEnv(t)
	t.Setenv(platformLimitEnv, "")
	for size, ok := range map[int]bool{1 << 20: true, (1 << 20) + 1: false} {
		h, _ := platformPlanResponse(t, 200, platformPlanPadded(size))
		out, _, err := platformPlanGet(t, "json", context.Background())
		assert.Len(t, h.paths, 1)
		if ok {
			require.NoError(t, err)
			assert.NotEmpty(t, out)
			continue
		}
		require.Error(t, err)
		assert.Contains(t, err.Error(), "platform plan response exceeds the 1048576 byte limit")
		assert.Contains(t, err.Error(), platformLimitEnv)
		assert.Contains(t, err.Error(), "at most 33554432")
	}
}

func TestPlatformResponseLimitRaised(t *testing.T) {
	platformPlanEnv(t)
	t.Setenv(platformLimitEnv, " 2097152 ")
	h, _ := platformPlanResponse(t, 200, platformPlanPadded(2<<20))
	out, _, err := platformPlanGet(t, "json", context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, out)
	assert.Len(t, h.paths, 1)

	h, _ = platformPlanResponse(t, 200, platformPlanPadded((2<<20)+1))
	_, _, err = platformPlanGet(t, "json", context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 2097152 byte limit")
	assert.Len(t, h.paths, 1)
}

func TestPlatformResponseLimitReadPerCall(t *testing.T) {
	platformPlanEnv(t)
	t.Setenv(platformLimitEnv, "2097152")
	platformPlanResponse(t, 200, platformPlanPadded(2<<20))
	_, _, err := platformPlanGet(t, "json", context.Background())
	require.NoError(t, err)
	t.Setenv(platformLimitEnv, "1048576")
	platformPlanResponse(t, 200, platformPlanPadded(2<<20))
	_, _, err = platformPlanGet(t, "json", context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 1048576 byte limit")
}

func TestPlatformResponseLimitBounds(t *testing.T) {
	for _, value := range []string{"1024", "33554432", "00001024", "000001024", strings.Repeat("0", 4000) + "1024"} {
		t.Run("accepts "+value[:min(len(value), 12)], func(t *testing.T) {
			platformPlanEnv(t)
			t.Setenv(platformLimitEnv, value)
			platformPlanResponse(t, 200, platformPlanFixture)
			_, _, err := platformPlanGet(t, "json", context.Background())
			require.NoError(t, err)
		})
	}
}

func TestPlatformResponseLimitInvalidFailsBeforeRequest(t *testing.T) {
	for _, value := range []string{"0", "1023", "33554433", "-5", "+2048", "1e6", "1_000_000", "0x400", "12 3", "abc", strings.Repeat("9", 4000)} {
		t.Run(value[:min(len(value), 12)], func(t *testing.T) {
			platformPlanEnv(t)
			t.Setenv(platformLimitEnv, value)
			h, _ := platformPlanResponse(t, 200, platformPlanFixture)
			out, sinks, err := platformPlanGet(t, "json", context.Background())
			platformPlanRejected(t, out, sinks, err, platformLimitEnv)
			assert.Contains(t, err.Error(), "between 1024 and 33554432")
			assert.Empty(t, h.paths)
		})
	}
	t.Run("platform-ladder", func(t *testing.T) {
		platformPlanEnv(t)
		t.Setenv(platformLimitEnv, "abc")
		h := &hookTransport{handle: func(*http.Request) (int, string) { return 200, "[]" }}
		platformPlanHTTPClient = &http.Client{Transport: h}
		_, _, err := platformPlanRun(t, context.Background(), "platform-ladder", "configs")
		require.Error(t, err)
		assert.Contains(t, err.Error(), platformLimitEnv)
		assert.Empty(t, h.paths)
	})
}
