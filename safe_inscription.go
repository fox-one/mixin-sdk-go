package mixin

import (
	"context"
	"strconv"
	"time"

	"github.com/fox-one/mixin-sdk-go/v3/mixinnet"
)

type (
	SafeCollection struct {
		AssetKey       string        `json:"asset_key,omitempty"`
		CollectionHash mixinnet.Hash `json:"collection_hash,omitempty"`
		Description    string        `json:"description,omitempty"`
		IconURL        string        `json:"icon_url,omitempty"`
		KernelAssetID  mixinnet.Hash `json:"kernel_asset_id,omitempty"`
		MinimumPrice   string        `json:"minimum_price,omitempty"`
		Name           string        `json:"name,omitempty"`
		Supply         string        `json:"supply,omitempty"`
		Symbol         string        `json:"symbol,omitempty"`
		Type           string        `json:"type,omitempty"`
		Unit           string        `json:"unit,omitempty"`
		CreatedAt      time.Time     `json:"created_at,omitempty"`
		UpdatedAt      time.Time     `json:"updated_at,omitempty"`
	}

	SafeCollectible struct {
		CollectionHash  mixinnet.Hash `json:"collection_hash,omitempty"`
		ContentType     string        `json:"content_type,omitempty"`
		ContentURL      string        `json:"content_url,omitempty"`
		InscriptionHash mixinnet.Hash `json:"inscription_hash,omitempty"`
		OccupiedBy      string        `json:"occupied_by,omitempty"`
		Owner           string        `json:"owner,omitempty"`
		Recipient       string        `json:"recipient,omitempty"`
		Sequence        int64         `json:"sequence,omitempty"`
		Type            string        `json:"type,omitempty"`
		CreatedAt       time.Time     `json:"created_at,omitempty"`
		UpdatedAt       time.Time     `json:"updated_at,omitempty"`
	}
)

// ReadSafeCollection reads from Mixin's public API.
//
// Requires a credential in ctx; without one it returns ErrCredentialRequired.
// Prefer Client.ReadSafeCollection.
func ReadSafeCollection(ctx context.Context, collectionHash string) (*SafeCollection, error) {
	if _, ok := signerFromContext(ctx); !ok {
		return nil, ErrCredentialRequired
	}
	resp, err := Request(ctx).Get("/safe/inscriptions/collections/" + collectionHash)
	if err != nil {
		return nil, err
	}

	var collection SafeCollection
	if err := UnmarshalResponse(resp, &collection); err != nil {
		return nil, err
	}

	return &collection, nil
}

// ReadSafeCollection is the package-level ReadSafeCollection signed with the client's credential.
func (c *Client) ReadSafeCollection(ctx context.Context, collectionHash string) (*SafeCollection, error) {
	return ReadSafeCollection(c.authContext(ctx), collectionHash)
}

// ReadSafeCollectible reads from Mixin's public API.
//
// Requires a credential in ctx; without one it returns ErrCredentialRequired.
// Prefer Client.ReadSafeCollectible.
func ReadSafeCollectible(ctx context.Context, inscriptionHash string) (*SafeCollectible, error) {
	if _, ok := signerFromContext(ctx); !ok {
		return nil, ErrCredentialRequired
	}
	resp, err := Request(ctx).Get("/safe/inscriptions/items/" + inscriptionHash)
	if err != nil {
		return nil, err
	}

	var collectible SafeCollectible
	if err := UnmarshalResponse(resp, &collectible); err != nil {
		return nil, err
	}

	return &collectible, nil
}

// ReadSafeCollectible is the package-level ReadSafeCollectible signed with the client's credential.
func (c *Client) ReadSafeCollectible(ctx context.Context, inscriptionHash string) (*SafeCollectible, error) {
	return ReadSafeCollectible(c.authContext(ctx), inscriptionHash)
}

// ReadSafeCollectibles reads from Mixin's public API.
//
// Requires a credential in ctx; without one it returns ErrCredentialRequired.
// Prefer Client.ReadSafeCollectibles.
func ReadSafeCollectibles(ctx context.Context, collectionHash string, offset int) ([]*SafeCollectible, error) {
	if _, ok := signerFromContext(ctx); !ok {
		return nil, ErrCredentialRequired
	}
	params := make(map[string]string)

	if offset > 0 {
		params["offset"] = strconv.Itoa(offset)
	}

	resp, err := Request(ctx).SetQueryParams(params).Get("/safe/inscriptions/collections/" + collectionHash + "/items")
	if err != nil {
		return nil, err
	}

	var response []*SafeCollectible
	if err := UnmarshalResponse(resp, &response); err != nil {
		return nil, err
	}

	return response, nil
}

// ReadSafeCollectibles is the package-level ReadSafeCollectibles signed with the client's credential.
func (c *Client) ReadSafeCollectibles(ctx context.Context, collectionHash string, offset int) ([]*SafeCollectible, error) {
	return ReadSafeCollectibles(c.authContext(ctx), collectionHash, offset)
}
