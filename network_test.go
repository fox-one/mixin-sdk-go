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

// The package-level public API helpers must refuse to send a request without
// a credential; the Client methods sign with the client's token. This mirrors
// the v3 change in #198/#199.
func TestPublicAPIRequiresCredentialAndSigns(t *testing.T) {
	const infHash = "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	client := NewFromAccessToken("token")
	empty := &Client{}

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
		{"ReadMultisigAssets", "/network/assets/multisig", `[{"asset_id":"id"}]`,
			func() (any, error) { return ReadMultisigAssets(ctx) },
			func() (any, error) { return client.ReadMultisigAssets(ctx) }},
		{"ReadExternalTransactions", "/external/transactions", `[]`,
			func() (any, error) { return ReadExternalTransactions(ctx, "", "", "") },
			func() (any, error) { return client.ReadExternalTransactions(ctx, "", "", "") }},
		{"ReadSafeCollection", "/safe/inscriptions/collections/" + infHash, `{"name":"n"}`,
			func() (any, error) { return ReadSafeCollection(ctx, infHash) },
			func() (any, error) { return client.ReadSafeCollection(ctx, infHash) }},
		{"ReadSafeCollectible", "/safe/inscriptions/items/" + infHash, `{"sequence":7}`,
			func() (any, error) { return ReadSafeCollectible(ctx, infHash) },
			func() (any, error) { return client.ReadSafeCollectible(ctx, infHash) }},
		{"ReadSafeCollectibles", "/safe/inscriptions/collections/" + infHash + "/items?offset=9", `[{"sequence":7}]`,
			func() (any, error) { return ReadSafeCollectibles(ctx, infHash, 9) },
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

			// Without a credential the helper must refuse and send nothing.
			_, err := c.plain()
			require.ErrorIs(t, err, ErrCredentialRequired)
			require.Nil(t, got)

			signed, err := c.signed()
			require.NoError(t, err)
			require.NotNil(t, signed)
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, c.uri, got.URL.RequestURI())
			require.Equal(t, "Bearer token", got.Header.Get("Authorization"))
		})
	}

	// A zero-value Client has no signer, so it must stay unsigned and refuse.
	_, err := empty.ReadTicker(ctx, "id", at)
	require.ErrorIs(t, err, ErrCredentialRequired)
	_, err = empty.ReadNetworkInfo(ctx)
	require.ErrorIs(t, err, ErrCredentialRequired)
}
