<img align="right" width="256px" src="https://raw.githubusercontent.com/fox-one/mixin-sdk-go/master/logo/logo.png">

# mixin-sdk-go
Golang sdk for Mixin Network & Mixin Messenger

## Install

`go get -u github.com/fox-one/mixin-sdk-go/v3`

## Version

`v3` is the latest version. It only supports the Mixin Safe (UTXO based) network and
has removed all the legacy APIs (e.g. legacy `Transfer`, `Withdraw`, multisig and
collectibles).

> If you need the legacy version of the APIs, please use `v2`:
>
> `go get -u github.com/fox-one/mixin-sdk-go/v2`

## Features

* **Comprehensive** most of the Mixin Network & Mixin Messenger api supported
* **Security** verify Response `X-Request-ID` & signature automatically
* **Flexible** initialize [Client](https://github.com/fox-one/mixin-sdk-go/blob/master/client.go) from `keystore`, `ed25519_oauth_token` or `access_token`

## Examples

See [_examples/](https://github.com/fox-one/mixin-sdk-go/blob/master/_examples/) for a variety of examples.

**Quick Start**

```go
package main

import (
	"context"
	"log"

	"github.com/fox-one/mixin-sdk-go/v3"
)

func main() {
	ctx := context.Background()
	s := &mixin.Keystore{
		ClientID:   "",
		SessionID:  "",
		PrivateKey: "",
		PinToken: "",
	}

	client, err := mixin.NewFromKeystore(s)
	if err != nil {
		log.Panicln(err)
	}

	user, err := client.UserMe(ctx)
	if err != nil {
		log.Printf("UserMe: %v", err)
		return
	}

	log.Println("user id", user.UserID)
}
```

## Request headers

Call `mixin.UseUserAgent("MyApp")` at startup to set the User-Agent for REST
requests and Blaze handshakes. Pass an empty string to restore the SDK default.

For signed requests, the SDK uses the same ID for the JWT `jti` and the
`X-Request-ID` header. An explicit header takes precedence over
`mixin.WithRequestID(ctx, id)`. Otherwise the SDK generates a fresh ID.

## Authentication

Mixin's API requires a credential. Create a client with `NewFromKeystore`,
`NewFromAccessToken` or `NewFromOauthKeystore` and use its methods (e.g.
`client.ReadTicker`, `client.ReadNetworkAsset`, `client.ReadSafeCollection`).
The package-level helpers for these APIs were removed, so code that still
calls them does not compile after upgrading. Requests built with
`mixin.Request(ctx)` are signed only if `ctx` carries a signer
(`mixin.WithSigner`).

## Error handling?

check error code by `mixin.IsErrorCodes`

```go
if _, err := client.UserMe(ctx); err != nil {
    switch {
    case mixin.IsErrorCodes(err,mixin.Unauthorized,mixin.EndpointNotFound):
    	// handle unauthorized error
    case mixin.IsErrorCodes(err,mixin.InsufficientBalance):
        // handle insufficient balance error
    default:
    }
}
```

