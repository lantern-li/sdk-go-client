# TPC-C Benchmark Implementation for ChainMaker

This is a partial implementation of the TPC-C benchmark targeting ChainMaker smart contracts. It implements the **Payment** and **New-Order** transactions with exact TPC-C specification compliance for workload distribution, data generation, and transaction semantics.

## Data Structures (Tables)

The implementation uses 5 core TPC-C tables stored in ChainMaker's two-level key-value state:

### 1. Warehouse (`w_{w_id}`)
- **Key format**: `w_{w_id}` (e.g., `w_1`, `w_2`)
- **Fields**:
  - `w_tax`: Tax rate (scaled by 10000, e.g., 0.0500 → 500)
  - `w_ytd`: Year-to-date balance (money in cents)
- **Row count**: W warehouses (default: 4, configurable via `-warehouses`)

### 2. District (`d_{w_id}_{d_id}`)
- **Key format**: `d_{w_id}_{d_id}` (e.g., `d_1_5`)
- **Fields**:
  - `d_tax`: Tax rate (scaled by 10000)
  - `d_ytd`: Year-to-date balance (money in cents)
  - `d_next_o_id`: Next available order ID
- **Row count**: W × 10 districts (default: 40)

### 3. Customer (`c_{w_id}_{d_id}_{c_id}`)
- **Key format**: `c_{w_id}_{d_id}_{c_id}` (e.g., `c_2_7_1500`)
- **Fields**:
  - `c_discount`: Discount rate (scaled by 10000)
  - `c_balance`: Account balance (money in cents, can be negative)
  - `c_ytd_payment`: Year-to-date payment total
  - `c_payment_cnt`: Lifetime payment count
- **Row count**: W × 10 × 3000 customers (default: 120,000)

### 4. Item (`i_{i_id}`)
- **Key format**: `i_{i_id}` (e.g., `i_50000`)
- **Fields**:
  - `i_price`: Item price (money in cents)
- **Row count**: 100,000 items (global pool, official TPC-C scale)

### 5. Stock (`s_{w_id}_{i_id}`)
- **Key format**: `s_{w_id}_{i_id}` (e.g., `s_3_75000`)
- **Fields**:
  - `s_quantity`: Current stock level (units)
  - `s_ytd`: Year-to-date quantity sold
  - `s_order_cnt`: Lifetime order count
  - `s_remote_cnt`: Remote supply count (cross-warehouse orders)
- **Row count**: W × 100,000 stock records (default: 400,000)

## Initialization Process

Run with `-mode init` or `-mode both`:
```bash
go run TPC-C/*.go -mode init -warehouses 4 -items 100000
```

### Load Order
1. **Items** (global pool, 1..100000)
2. **Warehouses** (1..W)
3. **Stock** (W × 100000 records, one per warehouse-item pair)
4. **Districts** (W × 10)
5. **Customers** (W × 10 × 3000)

### Initial Values
- **Item.i_price**: uniform random [100, 10000] cents ($1.00 - $100.00)
- **Warehouse.w_tax**: uniform random [0, 2000] (0.0% - 20.0%)
- **Warehouse.w_ytd**: 30,000,000 cents ($300,000.00)
- **District.d_tax**: uniform random [0, 2000]
- **District.d_ytd**: 3,000,000 cents ($30,000.00)
- **District.d_next_o_id**: 3001 (assumes 3000 historical orders)
- **Customer.c_discount**: uniform random [0, 5000] (0.0% - 50.0%)
- **Customer.c_balance**: -1000 cents (-$10.00, initial debt)
- **Customer.c_ytd_payment**: 1000 cents ($10.00)
- **Customer.c_payment_cnt**: 1
- **Stock.s_quantity**: uniform random [10, 100] units
- **Stock.s_ytd**: 0
- **Stock.s_order_cnt**: 0
- **Stock.s_remote_cnt**: 0

### Batch Loading
Data is loaded in batches of 1000 rows per transaction (configurable via `-batchSize`) using parallel goroutines (default: 5 per table, via `-goroutines`). Each batch transaction invokes `load_*_batch` contract methods with comma-separated parallel arrays.

## Workload Transactions

Run with `-mode workload` or `-mode both`:
```bash
go run TPC-C/*.go -mode workload -txCount 100000 -workloadGoroutines 20
```

The workload generates two transaction types with 50/50 mix:

### Payment Transaction (~50% of workload)

#### Behavior
Simulates a customer making a payment to their account. The payment increases warehouse and district year-to-date balances and decreases the customer's outstanding balance.

#### Operations
1. **Select paying warehouse/district**: `w_id`, `d_id` (home terminal)
2. **Select customer**: 85% local (same `w_id`/`d_id`), 15% remote (different warehouse)
   - Customer ID selected via **NURand(1023, 1, 3000, C_1023)** distribution
3. **Generate payment amount**: uniform random [100, 500000] cents ($1.00 - $5000.00)
4. **Update state**:
   - `W_YTD += h_amount`
   - `D_YTD += h_amount`
   - `C_BALANCE -= h_amount` (debt increases)
   - `C_YTD_PAYMENT += h_amount`
   - `C_PAYMENT_CNT += 1`

#### Read Set
- Warehouse: `w_ytd`
- District: `d_ytd`
- Customer: `c_balance`, `c_ytd_payment`, `c_payment_cnt`

#### Write Set
- Warehouse: `w_ytd`
- District: `d_ytd`
- Customer: `c_balance`, `c_ytd_payment`, `c_payment_cnt`

#### Locality
- **85% local**: customer's home warehouse = payment terminal warehouse
- **15% remote**: customer from different warehouse (cross-warehouse payment)

---

### New-Order Transaction (~50% of workload)

#### Behavior
Simulates a customer placing a new order with 5-15 line items. Reads item prices and warehouse/district tax rates, reserves the next order ID, updates stock levels with automatic restocking when inventory drops below 10 units.

#### Operations
1. **Select warehouse/district/customer**: `w_id`, `d_id`, `c_id` (via NURand)
2. **Generate order lines**: uniform random [5, 15] items
   - Each item ID selected via **NURand(8191, 1, 100000, C_8191)**
   - **1% abort rate**: last item forced to non-existent ID (items + 1), transaction rolls back
   - **1% remote supply**: supply warehouse differs from home warehouse
   - Quantity per line: uniform random [1, 10] units
3. **Reserve order ID**: read and increment `D_NEXT_O_ID`
4. **Read pricing**: `W_TAX`, `D_TAX`, `C_DISCOUNT`, `I_PRICE` (per item)
5. **Update stock** (per item):
   - `S_QUANTITY -= ol_quantity`
   - **Restock rule**: if new quantity < 10, add 91 units (official TPC-C spec)
   - `S_YTD += ol_quantity`
   - `S_ORDER_CNT += 1`
   - `S_REMOTE_CNT += 1` (only if supply warehouse ≠ home warehouse)
6. **Compute total**: `subtotal × (1 - C_DISCOUNT) × (1 + W_TAX + D_TAX)`

#### Read Set (for order with N items)
- Warehouse: `w_tax`
- District: `d_tax`, `d_next_o_id`
- Customer: `c_discount`
- Item (×N): `i_price` (one read per order line)
- Stock (×N): `s_quantity`, `s_ytd`, `s_order_cnt`, `s_remote_cnt`

#### Write Set
- District: `d_next_o_id` (incremented by 1)
- Stock (×N): `s_quantity`, `s_ytd`, `s_order_cnt`, `s_remote_cnt` (4 fields per item)

#### Special Cases
- **1% abort**: last item ID = 100001 (non-existent), transaction fails on item lookup
- **1% remote supply**: some line items sourced from different warehouse (increments `s_remote_cnt`)

---

## NURand Distribution

TPC-C uses a **non-uniform random** distribution to create realistic hotspots (popular customers/items):

```
NURand(A, x, y, C) = (((random(0, A) | random(x, y)) + C) % (y - x + 1)) + x
```

- **Customer ID**: `NURand(1023, 1, 3000, C_1023)` where `C_1023 ∈ [0, 1023]` chosen once at startup
- **Item ID**: `NURand(8191, 1, 100000, C_8191)` where `C_8191 ∈ [0, 8191]` chosen once at startup

The constants `C_1023` and `C_8191` are randomly generated per run and held fixed for the entire workload, ensuring repeatable hotspot patterns.

## Fixed-Point Arithmetic

All money and rate values use **deterministic integer math** (no floats in WASM):
- **Money**: pre-scaled by 100 (cents), e.g., $12.34 → 1234
- **Rates** (tax/discount): scaled by 10000, e.g., 0.0500 → 500

The contract performs all arithmetic in `i64` with overflow protection via `i128` intermediates.

## Usage

### Initialize database
```bash
go run TPC-C/*.go -mode init \
  -warehouses 4 \
  -items 100000 \
  -sdkConfig ./config/sdk_config.yml \
  -contractType tpcc_row \
  -contractName tpcc_contract
```

`-contractType` selects which contract wasm to deploy/invoke when `-wasmPath` is
not given explicitly: `tpcc` (field-level, `./config/tpcc.wasm`) or `tpcc_row`
(row-level, `./config/tpcc_row.wasm`, the default). Pass `-wasmPath` directly to
override the path outright. Use a distinct `-contractName` per contract type so
both can be deployed side by side on the same chain for benchmarking.

### Run workload
```bash
go run TPC-C/*.go -mode workload \
  -txCount 100000 \
  -workloadGoroutines 20 \
  -warehouses 4 \
  -items 100000
```

### Initialize + workload (combined)
```bash
go run TPC-C/*.go -mode both \
  -warehouses 4 \
  -txCount 50000 \
  -workloadGoroutines 20
```

### Key Flags
- `-mode`: `init` / `workload` / `both`
- `-warehouses`: Number of warehouses (default: 4)
- `-items`: Global item count (default: 100000, official TPC-C scale)
- `-txCount`: Total transactions to generate in workload mode (default: 100000)
- `-workloadGoroutines`: Concurrent transaction generators (default: 20)
- `-batchSize`: Rows per batch during initialization (default: 1000)
- `-verify`: Run spot-check queries after initialization (default: true)

## Notes

- **Async invocation**: Workload uses `InvokeContract(..., withSyncResult=false)` for maximum throughput. The returned success/failure only reflects whether the node accepted the transaction into its mempool, not the on-chain execution result.
- **State key format**: Changed from colon-separated (`w:1`) to underscore-separated (`w_1`) to comply with ChainMaker's key validation rules `[0-9a-zA-Z._]`.
- **Partial TPC-C**: This implementation covers only Payment and New-Order transactions. The full TPC-C spec includes Order-Status, Delivery, and Stock-Level transactions (not implemented).
