package discounts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientResolveSingle(t *testing.T) {
	var gotPath, gotMethod, gotID, gotExecutor string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		gotID, _ = body["discountId"].(string)
		gotExecutor, _ = body["recipeExecutor"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "discount-http-attempt")
		_, _ = w.Write([]byte(`{` +
			`"discountId":"0x` + hash64 + `",` +
			`"discountPrecision":"100000000","recipeHash":"0x` + hash64 + `","minOracleValue":"200","maxOracleValue":"300",` +
			`"discount":{"adapter":"0x0000000000000000000000000000000000000abc",` +
			`"tokenToRedeem":"0x0000000000000000000000000000000000000def",` +
			`"discount":"123","signer":"0x0000000000000000000000000000000000000aaa",` +
			`"protocol":"0x0000000000000000000000000000000000000bbb","nonce":"2","deadline":1900000000},` +
			`"signerSignature":"0xdead","protocolDeadline":1900000001,"protocolSignature":"0xbeef"}`))
	}))
	defer srv.Close()

	id := "0x" + hash64
	executor := "0x0000000000000000000000000000000000000043"
	res, err := NewClient(srv.URL).Resolve(context.Background(), id, executor)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if gotPath != "/api-internal/v1/discounts" || gotMethod != http.MethodPost || gotID != id || gotExecutor != executor {
		t.Fatalf("request = path %q method %q id %q executor %q", gotPath, gotMethod, gotID, gotExecutor)
	}
	if res.RequestID != "discount-http-attempt" {
		t.Fatalf("request ID = %q, want response header", res.RequestID)
	}
	if res.Discount.Adapter != "0x0000000000000000000000000000000000000abc" ||
		res.Discount.Discount != "123" || res.Discount.Nonce != "2" ||
		res.Discount.Deadline != 1900000000 {
		t.Fatalf("discount terms = %+v", res.Discount)
	}
	if res.DiscountPrecision != "100000000" || res.SignerSignature != "0xdead" || res.ProtocolSignature != "0xbeef" || res.ProtocolDeadline != 1900000001 {
		t.Fatalf("resolved = %+v", res)
	}
	if res.RecipeHash.Hex() != id || res.OracleRange.Min == nil || res.OracleRange.Min.Int64() != 200 ||
		res.OracleRange.Max == nil || res.OracleRange.Max.Int64() != 300 {
		t.Fatalf("resolved scope = %s, %+v", res.RecipeHash, res.OracleRange)
	}
}

func TestClientResolveBatchSingleEntryAccepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "discount-http-attempt")
		_, _ = w.Write([]byte(`{` +
			`"discounts":[{"discountId":"0x` + hash64 + `",` +
			`"discountPrecision":"1000000",` +
			`"discount":{"adapter":"0x0000000000000000000000000000000000000abc",` +
			`"tokenToRedeem":"0x0000000000000000000000000000000000000def",` +
			`"discount":"123","signer":"0x0000000000000000000000000000000000000aaa",` +
			`"protocol":"0x0000000000000000000000000000000000000bbb","nonce":"2","deadline":1900000000},` +
			`"signerSignature":"0xdead","protocolDeadline":1900000001,"protocolSignature":"0xbeef"}]}`))
	}))
	defer srv.Close()

	res, err := NewClient(srv.URL).Resolve(context.Background(), "0x"+hash64, "")
	if err != nil {
		t.Fatalf("Resolve batch: %v", err)
	}
	if res.RequestID != "discount-http-attempt" {
		t.Fatalf("request ID = %q, want response header", res.RequestID)
	}
	if res.DiscountPrecision != "1000000" || res.Discount.Adapter != "0x0000000000000000000000000000000000000abc" || res.SignerSignature != "0xdead" {
		t.Fatalf("resolved from batch = %+v", res)
	}
}

func TestClientResolveBatchMultipleRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entry := `{"discountId":"0x` + hash64 + `",` +
			`"discount":{"adapter":"0x0000000000000000000000000000000000000abc",` +
			`"tokenToRedeem":"0x0000000000000000000000000000000000000def",` +
			`"discount":"1","signer":"0x0000000000000000000000000000000000000aaa",` +
			`"protocol":"0x0000000000000000000000000000000000000bbb","nonce":"2","deadline":1900000000},` +
			`"signerSignature":"0xdead","protocolDeadline":1900000001,"protocolSignature":"0xbeef"}`
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "discount-http-attempt")
		_, _ = w.Write([]byte(`{"discounts":[` +
			entry + `,` + entry + `]}`))
	}))
	defer srv.Close()

	if _, err := NewClient(srv.URL).Resolve(context.Background(), "0x"+hash64, ""); err == nil {
		t.Fatalf("expected an error when the backend resolves more than one discount")
	}
}

func TestClientListDiscounts(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "discount-http-attempt")
		_, _ = w.Write([]byte(`{` +
			`"protocol":"0x0000000000000000000000000000000000000bbb","discounts":[` +
			`{"discountId":"0x` + hash64 + `","adapter":"0x0000000000000000000000000000000000000abc",` +
			`"tokenToRedeem":"0x0000000000000000000000000000000000000def",` +
			`"collateral":"0x0000000000000000000000000000000000000c01","collateralDecimals":6,"discountPrecision":"1000000",` +
			`"discount":"10","signer":"0x0000000000000000000000000000000000000aaa","deadline":1900000000,` +
			`"blockNumber":"123","maxAssets":"5000","maxOracleValue":"300"}]}`))
	}))
	defer srv.Close()

	resp, err := NewClient(srv.URL).ListDiscounts(context.Background())
	if err != nil {
		t.Fatalf("ListDiscounts: %v", err)
	}
	if gotPath != "/api-internal/v1/discounts" {
		t.Fatalf("path = %q", gotPath)
	}
	if resp.RequestID != "discount-http-attempt" {
		t.Fatalf("request ID = %q, want response header", resp.RequestID)
	}
	if len(resp.Discounts) != 1 || resp.Discounts[0].CollateralDecimals != 6 ||
		resp.Discounts[0].MaxAssets != "5000" || resp.Discounts[0].Deadline != 1900000000 || resp.Discounts[0].DiscountPrecision != "1000000" {
		t.Fatalf("discounts = %+v", resp.Discounts)
	}
	if bounds := resp.Discounts[0].OracleRange; bounds.Min != nil || bounds.Max == nil || bounds.Max.Int64() != 300 {
		t.Fatalf("listed range = %+v", bounds)
	}
}

func TestClientPreservesBaseURLPathPrefix(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "discount-http-attempt")
		_, _ = w.Write([]byte(
			`{` +
				`"protocol":"0x0000000000000000000000000000000000000001","discounts":[]}`,
		))
	}))
	defer srv.Close()

	if _, err := NewClient(srv.URL + "/backend").ListDiscounts(t.Context()); err != nil {
		t.Fatalf("ListDiscounts: %v", err)
	}
	if gotPath != "/backend/api-internal/v1/discounts" {
		t.Fatalf("path = %q, want prefixed internal path", gotPath)
	}
}

const hash64 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
