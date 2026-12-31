package mixin

import "context"

// ReadMultisigAssets reads Mixin's public multisig asset list.
func (c *Client) ReadMultisigAssets(ctx context.Context) ([]*Asset, error) {
	resp, err := c.Request(ctx).Get("/network/assets/multisig")
	if err != nil {
		return nil, err
	}

	var assets []*Asset
	if err := UnmarshalResponse(resp, &assets); err != nil {
		return nil, err
	}

	return assets, nil
}
