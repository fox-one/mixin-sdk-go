package mixin

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicAPISigning(t *testing.T) {
	const hash = "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	client := NewFromAccessToken("token")

	cases := []struct {
		name, uri, data string
		plain, signed   func() (any, error)
	}{
		{"ReadNetworkInfo", "/network", `{"type":"network"}`,
			func() (any, error) { return ReadNetworkInfo(ctx) },
			func() (any, error) { return client.ReadNetworkInfo(ctx) }},
		{"ReadNetworkAsset", "/network/assets/id", `{"asset_id":"id"}`,
			func() (any, error) { return ReadNetworkAsset(ctx, "id") },
			func() (any, error) { return client.ReadNetworkAsset(ctx, "id") }},
		{"ReadTopNetworkAssets", "/network/assets/top", `[{"asset_id":"id"}]`,
			func() (any, error) { return ReadTopNetworkAssets(ctx) },
			func() (any, error) { return client.ReadTopNetworkAssets(ctx) }},
		{"ReadNetworkAssetsBySymbol", "/network/assets/search/BTC", `[{"asset_id":"id"}]`,
			func() (any, error) { return ReadNetworkAssetsBySymbol(ctx, "BTC") },
			func() (any, error) { return client.ReadNetworkAssetsBySymbol(ctx, "BTC") }},
		{"ReadTicker", "/network/ticker?asset=id&offset=2026-01-02T03%3A04%3A05Z", `{"price_usd":"1.5"}`,
			func() (any, error) { return ReadTicker(ctx, "id", at) },
			func() (any, error) { return client.ReadTicker(ctx, "id", at) }},
		{"ReadSafeCollection", "/safe/inscriptions/collections/" + hash, `{"name":"n"}`,
			func() (any, error) { return ReadSafeCollection(ctx, hash) },
			func() (any, error) { return client.ReadSafeCollection(ctx, hash) }},
		{"ReadSafeCollectible", "/safe/inscriptions/items/" + hash, `{"sequence":7}`,
			func() (any, error) { return ReadSafeCollectible(ctx, hash) },
			func() (any, error) { return client.ReadSafeCollectible(ctx, hash) }},
		{"ReadSafeCollectibles", "/safe/inscriptions/collections/" + hash + "/items?offset=9", `[{"sequence":7}]`,
			func() (any, error) { return ReadSafeCollectibles(ctx, hash, 9) },
			func() (any, error) { return client.ReadSafeCollectibles(ctx, hash, 9) }},
	}

	httpClient := GetClient()
	prev := httpClient.Transport
	t.Cleanup(func() { httpClient.Transport = prev })

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got *http.Request
			httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				got = r
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type": {"application/json"},
						xRequestID:     {r.Header.Get(xRequestID)},
					},
					Body:    io.NopCloser(strings.NewReader(`{"data":` + c.data + `}`)),
					Request: r,
				}, nil
			})

			plain, err := c.plain()
			require.NoError(t, err)
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, c.uri, got.URL.RequestURI())
			require.Empty(t, got.Header.Get("Authorization"))

			signed, err := c.signed()
			require.NoError(t, err)
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, c.uri, got.URL.RequestURI())
			require.Equal(t, "Bearer token", got.Header.Get("Authorization"))
			require.Equal(t, plain, signed)
		})
	}
}
