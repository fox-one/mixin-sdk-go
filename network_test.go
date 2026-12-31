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

// TestPublicAPISigning verifies the Client methods for the public APIs send a
// signed request. The package-level helpers were removed, so callers must go
// through a Client (NewFromKeystore / NewFromAccessToken /
// NewFromOauthKeystore) -- upgrade failures surface at compile time.
func TestPublicAPISigning(t *testing.T) {
	const infHash = "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	client := NewFromAccessToken("token")

	cases := []struct {
		name, uri, data string
		call            func() (any, error)
	}{
		{"ReadNetworkInfo", "/network", `{"type":"network"}`,
			func() (any, error) { return client.ReadNetworkInfo(ctx) }},
		{"ReadNetworkAsset", "/network/assets/id", `{"asset_id":"id"}`,
			func() (any, error) { return client.ReadNetworkAsset(ctx, "id") }},
		{"ReadTopNetworkAssets", "/network/assets/top", `[{"asset_id":"id"}]`,
			func() (any, error) { return client.ReadTopNetworkAssets(ctx) }},
		{"ReadNetworkAssetsBySymbol", "/network/assets/search/BTC", `[{"asset_id":"id"}]`,
			func() (any, error) { return client.ReadNetworkAssetsBySymbol(ctx, "BTC") }},
		{"ReadTicker", "/network/ticker?asset=id&offset=2026-01-02T03%3A04%3A05Z", `{"price_usd":"1.5"}`,
			func() (any, error) { return client.ReadTicker(ctx, "id", at) }},
		{"ReadMultisigAssets", "/network/assets/multisig", `[{"asset_id":"id"}]`,
			func() (any, error) { return client.ReadMultisigAssets(ctx) }},
		{"ReadExternalTransactions", "/external/transactions", `[]`,
			func() (any, error) { return client.ReadExternalTransactions(ctx, "", "", "") }},
		{"ReadSafeCollection", "/safe/inscriptions/collections/" + infHash, `{"name":"n"}`,
			func() (any, error) { return client.ReadSafeCollection(ctx, infHash) }},
		{"ReadSafeCollectible", "/safe/inscriptions/items/" + infHash, `{"sequence":7}`,
			func() (any, error) { return client.ReadSafeCollectible(ctx, infHash) }},
		{"ReadSafeCollectibles", "/safe/inscriptions/collections/" + infHash + "/items?offset=9", `[{"sequence":7}]`,
			func() (any, error) { return client.ReadSafeCollectibles(ctx, infHash, 9) }},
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

			signed, err := c.call()
			require.NoError(t, err)
			require.NotNil(t, got)
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, c.uri, got.URL.RequestURI())
			require.Equal(t, "Bearer token", got.Header.Get("Authorization"))
			require.NotNil(t, signed)
		})
	}
}
