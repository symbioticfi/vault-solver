package threef

import (
	"context"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/circleattestation"
)

// attestationClient reads Circle's attestation API for CCTP v2 messages. It holds no credentials
// and is safe for concurrent calls.
type attestationClient struct{ c *circleattestation.APIClient }

func newAttestationClient(origin string) (*attestationClient, error) {
	if err := validateURL(origin); err != nil {
		return nil, errors.Errorf("attestationUrl: %w", err)
	}
	cfg := circleattestation.NewConfiguration()
	// The generated default server is Circle's sandbox; the origin always comes from config.
	cfg.Servers = circleattestation.ServerConfigurations{{URL: strings.TrimRight(origin, "/")}}
	cfg.HTTPClient = &http.Client{Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: boundedTransport{}}
	return &attestationClient{c: circleattestation.NewAPIClient(cfg)}, nil
}

// Messages lists the messages Circle holds for a burn transaction. A 404 means Circle does not know
// the transaction yet and returns no messages; every other failure is an error, so a burn is never
// read as unknown by accident.
func (a *attestationClient) Messages(ctx context.Context, sourceDomain uint32, burnTx common.Hash) ([]attestedMessage, error) {
	result, response, err := a.c.CCTPAPI.GetMessagesV2(ctx, int32(sourceDomain)).TransactionHash(burnTx.Hex()).Execute()
	closeResponse(response)
	if err != nil {
		if response != nil && response.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		return nil, errors.Errorf("circle attestation API (status %d): %w", status, err)
	}
	if result == nil {
		return nil, errors.New("circle attestation API returned an empty response")
	}
	messages := make([]attestedMessage, 0, len(result.Messages))
	for _, listed := range result.Messages {
		if listed.Status == nil || *listed.Status != circleattestation.COMPLETE {
			messages = append(messages, attestedMessage{})
			continue
		}
		message, err := hexutil.Decode(listed.GetMessage())
		if err != nil {
			return nil, errors.Errorf("circle attested message of %s is not hex: %w", burnTx.Hex(), err)
		}
		attestation, err := hexutil.Decode(listed.GetAttestation())
		if err != nil {
			return nil, errors.Errorf("circle attestation of %s is not hex: %w", burnTx.Hex(), err)
		}
		messages = append(messages, attestedMessage{Message: message, Attestation: attestation, Complete: true})
	}
	return messages, nil
}
