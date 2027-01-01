package mixin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The members hash of a withdrawal receiver is empty.
func TestDecodeWithdrawalReceiver(t *testing.T) {
	const body = `{"receivers":[{"members":[],"members_hash":"","destination":"0xabc","withdrawal_hash":"hash"}]}`

	var transaction SafeTransactionRequest
	require.NoError(t, json.Unmarshal([]byte(body), &transaction))
	require.Equal(t, "0xabc", transaction.Receivers[0].Destination)

	var multisig SafeMultisigRequest
	require.NoError(t, json.Unmarshal([]byte(body), &multisig))
	require.Equal(t, "0xabc", multisig.Receivers[0].Destination)
}
