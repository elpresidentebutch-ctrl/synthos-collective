package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSplitU256AndBuildCalldata(t *testing.T) {
	bh, err := ParseHex32("0x0000000000000000000000000000000100000000000000000000000000000002")
	if err != nil {
		t.Fatalf("ParseHex32(blockHash) failed: %v", err)
	}
	ah, err := ParseHex32("ffffffffffffffffffffffffffffffff0000000000000000000000000000000a")
	if err != nil {
		t.Fatalf("ParseHex32(appHash) failed: %v", err)
	}

	anchor := BlockAnchor{
		ChainID:   "synthos-mainnet-1",
		Height:    362000,
		BlockHash: bh,
		AppHash:   ah,
		BlockTime: 1795000000,
	}

	got := BuildCalldata(anchor)
	want := []string{
		"0x58610",
		"0x2",
		"0x1",
		"0xa",
		"0xffffffffffffffffffffffffffffffff",
		"0x6afd86c0",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d calldata elements, got %d", len(want), len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("calldata[%d] = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestParseCometStatus(t *testing.T) {
	sample := `{
		"result": {
			"node_info": { "network": "synthos-mainnet-1" },
			"sync_info": {
				"latest_block_hash": "1111111111111111111111111111111111111111111111111111111111111111",
				"latest_app_hash": "2222222222222222222222222222222222222222222222222222222222222222",
				"latest_block_height": "362500",
				"latest_block_time": "2026-11-19T20:00:00Z"
			}
		}
	}`
	anchor, err := ParseCometStatus([]byte(sample))
	if err != nil {
		t.Fatalf("ParseCometStatus failed: %v", err)
	}
	if anchor.ChainID != "synthos-mainnet-1" {
		t.Errorf("ChainID = %q, want synthos-mainnet-1", anchor.ChainID)
	}
	if anchor.Height != 362500 {
		t.Errorf("Height = %d, want 362500", anchor.Height)
	}
	if anchor.BlockTime != 1795118400 {
		t.Errorf("BlockTime = %d, want 1795118400", anchor.BlockTime)
	}
}

func TestFetchStarknetChainID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x534e5f5345504f4c4941"}`))
	}))
	defer srv.Close()

	chainID, err := FetchStarknetChainID(srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("FetchStarknetChainID failed: %v", err)
	}
	if chainID != "0x534e5f5345504f4c4941" {
		t.Errorf("chainID = %q, want 0x534e5f5345504f4c4941", chainID)
	}
}

func TestParseSynthosStatus(t *testing.T) {
	sample := `{
		"chain_id": "synthos-mainnet-1",
		"engine": "cometbft",
		"height": 679617,
		"tip": "0x1feac866ba82dec2dabf66d45456779520daecad04dcc2b8b941f8f11465df8a",
		"state_root": "0xbab8d4725efca8838f7b4258c82c27e8ae3ea1999955220b13e81ec8df571dc0",
		"latest_block_time": "2026-12-28T23:13:21Z"
	}`
	anchor, err := ParseStatus([]byte(sample))
	if err != nil {
		t.Fatalf("ParseStatus(SYNTHOS) failed: %v", err)
	}
	if anchor.ChainID != "synthos-mainnet-1" || anchor.Height != 679617 || anchor.BlockTime != 1798499601 {
		t.Fatalf("unexpected anchor: %+v", anchor)
	}
	want := "679617, 0x1feac866ba82dec2dabf66d45456779520daecad04dcc2b8b941f8f11465df8a_u256, 0xbab8d4725efca8838f7b4258c82c27e8ae3ea1999955220b13e81ec8df571dc0_u256, 1798499601"
	if got := SncastArgs(anchor); got != want {
		t.Errorf("SncastArgs =\n %s\nwant\n %s", got, want)
	}
}

func TestParseStatusStillAcceptsCometBFT(t *testing.T) {
	sample := `{"result":{"node_info":{"network":"synthos-mainnet-1"},"sync_info":{"latest_block_hash":"1111111111111111111111111111111111111111111111111111111111111111","latest_app_hash":"2222222222222222222222222222222222222222222222222222222222222222","latest_block_height":"10","latest_block_time":"2026-11-19T20:00:00Z"}}}`
	anchor, err := ParseStatus([]byte(sample))
	if err != nil || anchor.Height != 10 {
		t.Fatalf("ParseStatus(CometBFT) = %+v, %v", anchor, err)
	}
}

func TestParseSynthosStatusRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"zero height": `{"chain_id":"synthos-mainnet-1","height":0,"tip":"0x1feac866ba82dec2dabf66d45456779520daecad04dcc2b8b941f8f11465df8a","state_root":"0xbab8d4725efca8838f7b4258c82c27e8ae3ea1999955220b13e81ec8df571dc0","latest_block_time":"2026-12-28T23:13:21Z"}`,
		"short tip":   `{"chain_id":"synthos-mainnet-1","height":5,"tip":"0x1234","state_root":"0xbab8d4725efca8838f7b4258c82c27e8ae3ea1999955220b13e81ec8df571dc0","latest_block_time":"2026-12-28T23:13:21Z"}`,
		"bad time":    `{"chain_id":"synthos-mainnet-1","height":5,"tip":"0x1feac866ba82dec2dabf66d45456779520daecad04dcc2b8b941f8f11465df8a","state_root":"0xbab8d4725efca8838f7b4258c82c27e8ae3ea1999955220b13e81ec8df571dc0","latest_block_time":"yesterday"}`,
	}
	for name, sample := range cases {
		if _, err := ParseStatus([]byte(sample)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
