package mixin

import "context"

// ReadMultisigAssets reads Mixin's public multisig asset list.
//
// Requires a credential in ctx; without one it returns ErrCredentialRequired.
// Prefer Client.ReadMultisigAssets.
func ReadMultisigAssets(ctx context.Context) ([]*Asset, error) {
	if _, ok := signerFromContext(ctx); !ok {
		return nil, ErrCredentialRequired
	}
	resp, err := Request(ctx).Get("/network/assets/multisig")
	if err != nil {
		return nil, err
	}

	var assets []*Asset
	if err := UnmarshalResponse(resp, &assets); err != nil {
		return nil, err
	}

	return assets, nil
}

// ReadMultisigAssets is the package-level ReadMultisigAssets signed with the client's credential.
func (c *Client) ReadMultisigAssets(ctx context.Context) ([]*Asset, error) {
	return ReadMultisigAssets(c.authContext(ctx))
}
