package mixin

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReadExternalTransactions(t *testing.T) {
	ctx := context.Background()
	token := os.Getenv("MIXIN_ACCESS_TOKEN")
	if token == "" {
		t.Skip("MIXIN_ACCESS_TOKEN not set, skipping live public API test")
	}
	transactions, err := NewFromAccessToken(token).ReadExternalTransactions(ctx, "", "", "")
	if err != nil {
		t.Error(err)
		t.FailNow()
	}

	for _, transaction := range transactions {
		assert.NotEmpty(t, transaction.TransactionID)
		assert.True(t, transaction.Amount.IsPositive())
	}
}
