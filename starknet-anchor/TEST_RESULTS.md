# Starknet Anchor: Test Results

**Result: ✅ 5 passed, 0 failed** (`snforge test`) · ✅ contract builds (`scarb build`)

- **Date (UTC):** 2026-12-28T19:32:13Z
- **Source commit tested:** `c9b9d8962fcfffb3172575a65acd77ddd52545e3`, plus the `Scarb.toml` changes in this commit (no Cairo source changes)
- **Where:** run locally on the maintainer's machine (Ubuntu 22.04, x86_64). GitHub Actions was not used for this run.

## Toolchain
```
scarb 2.22.0 (5452a2aff 2026-11-25)
cairo: 2.22.0 (https://crates.io/crates/cairo-lang-compiler/2.22.0)
sierra: 1.10.0
arch: x86_64-unknown-linux-gnu
snforge 0.65.0
universal-sierra-compiler 2.12.0
```

## Source fingerprints (SHA-256)
```
620f91e58d18dd480db7884657d312db63a90b916f07647fa7e4d47eb67fc528  starknet-anchor/src/lib.cairo
ca397d9a7fd4ab97cb4fe12348d9e399cb10b7a4d04cec648421ef9035e9b69c  starknet-anchor/tests/test_anchor.cairo
```

## `scarb build`
```
Compiling synthos_anchor v0.1.0 (starknet-anchor/Scarb.toml)
    Finished `dev` profile target(s) in 3 seconds
```

## `snforge test`
```
Compiling test(synthos_anchor_unittest) synthos_anchor v0.1.0 (starknet-anchor/Scarb.toml)
   Compiling test(synthos_anchor_integrationtest) synthos_anchor_integrationtest v0.1.0 (starknet-anchor/Scarb.toml)
    Finished `dev` profile target(s) in 3 seconds


Collected 5 test(s) from synthos_anchor package
Running 5 test(s) from tests/
[PASS] synthos_anchor_integrationtest::test_anchor::test_anchor_rejects_non_increasing_height (l1_gas: ~0, l1_data_gas: ~864, l2_gas: ~4810630)
[PASS] synthos_anchor_integrationtest::test_anchor::test_anchor_happy_path (l1_gas: ~0, l1_data_gas: ~960, l2_gas: ~6192670)
[PASS] synthos_anchor_integrationtest::test_anchor::test_anchor_rejects_zero_hash (l1_gas: ~0, l1_data_gas: ~384, l2_gas: ~2039480)
[PASS] synthos_anchor_integrationtest::test_anchor::test_set_relayer_by_owner (l1_gas: ~0, l1_data_gas: ~384, l2_gas: ~2177320)
[PASS] synthos_anchor_integrationtest::test_anchor::test_anchor_rejects_non_relayer (l1_gas: ~0, l1_data_gas: ~384, l2_gas: ~2025410)
Running 0 test(s) from src/
Tests: 5 passed, 0 failed, 0 ignored, 0 filtered out

```

## Changes needed to run the tests on current tooling
Only `Scarb.toml` changed; the contract and tests are unchanged:
- Added `assert_macros = "2.22.0"` to `[dev-dependencies]` (required for `assert_eq!` on Cairo 2.22).
- Added `[tool.scarb] allow-prebuilt-plugins = ["snforge_std"]` so snforge's plugin is used prebuilt instead of being compiled from Rust source.

## Reproduce
```bash
cd starknet-anchor
scarb build
snforge test
```
