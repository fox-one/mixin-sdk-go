package mixin

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The package-level public APIs now require a credential. These tests hit
// the live network, so they need MIXIN_ACCESS_TOKEN (any valid token works)
// and skip otherwise.
func testClient(t *testing.T) *Client {
	t.Helper()
	token := os.Getenv("MIXIN_ACCESS_TOKEN")
	if token == "" {
		t.Skip("MIXIN_ACCESS_TOKEN not set, skipping live public API test")
	}
	return NewFromAccessToken(token)
}

func TestReadSafeCollection(t *testing.T) {
	ctx := context.Background()
	client := testClient(t)
	require := require.New(t)

	testCollectionHash := "b3979998b8b5e705d553288bffd96d4e1cc719f3ae0b01ecac8539e1df81c16f"

	collection, err := client.ReadSafeCollection(ctx, testCollectionHash)
	require.NoError(err, "ReadSafeCollection")
	require.NotNil(collection)
	t.Log(collection)
}
func TestReadSafeCollectible(t *testing.T) {
	ctx := context.Background()
	client := testClient(t)
	require := require.New(t)

	testInscriptionHash := "94d20f04829dcfb2c6d3cdb7ba94b3f6b402eb0537d6aa48f76e14d21e84c784"

	inscription, err := client.ReadSafeCollectible(ctx, testInscriptionHash)

	require.NoError(err, "ReadSafeInscription")
	require.NotNil(inscription)
	t.Log(inscription)
}

func TestReadSafeCollectibles(t *testing.T) {
	ctx := context.Background()
	client := testClient(t)
	require := require.New(t)

	testCollectionHash := "1a06ab68776e79a95ce35da5f44fed0bdebdc34571f4ae1fde24876408403f8e"

	collections, err := client.ReadSafeCollectibles(ctx, testCollectionHash, 50)
	require.NoError(err, "ReadSafeCollection")
	require.NotNil(collections)
	require.Equal(len(collections), 100)

	collections, err = client.ReadSafeCollectibles(ctx, testCollectionHash, 150)
	require.NoError(err, "ReadSafeCollection")
	require.NotNil(collections)
	require.Equal(len(collections), 100)
	t.Log(collections)
}
