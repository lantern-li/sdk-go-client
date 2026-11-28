package main

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"chainmaker.org/chainmaker/pb-go/v2/common"
	sdk "chainmaker.org/chainmaker/sdk-go/v2"
)

// ceilDiv returns ceil(a/b) for positive ints.
func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}

// randRange returns a uniform random int64 in [lo, hi] inclusive.
func randRange(rng *rand.Rand, lo, hi int64) int64 {
	return lo + rng.Int63n(hi-lo+1)
}

// csvInt64 joins a slice of int64 into a comma-separated string, matching
// the tpcc contract's parse_csv_i64 arg format.
func csvInt64(vals []int64) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strconv.FormatInt(v, 10)
	}
	return strings.Join(parts, ",")
}

// invoke calls a tpcc contract method with sync result and returns an error
// if the tx failed to commit successfully. Data loading needs correctness
// (later transactions read these rows), so unlike hot-path benchmarking
// invokes elsewhere in this repo, this always waits for the sync result.
func invoke(client *sdk.ChainClient, method string, kvs []*common.KeyValuePair) error {
	resp, err := client.InvokeContract(*contractName, method, "", kvs, -1, true)
	if err != nil {
		return err
	}
	if resp.Code != common.TxStatusCode_SUCCESS {
		return fmt.Errorf("code=%d msg=%s result=%s", resp.Code, resp.Message, resp.ContractResult.GetMessage())
	}
	return nil
}

// runBatches fans batch indices [0, numBatches) out across a fixed pool of
// goroutines, printing periodic progress, and reports final ok/fail counts.
func runBatches(label string, numBatches, goroutines int, work func(batchIdx int) error) {
	if goroutines < 1 {
		goroutines = 1
	}
	fmt.Printf("\n==================== Loading %s (%d batches) ====================\n", label, numBatches)

	ch := make(chan int, numBatches)
	for i := 0; i < numBatches; i++ {
		ch <- i
	}
	close(ch)

	var ok, failed int64
	start := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < goroutines; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range ch {
				if err := work(b); err != nil {
					atomic.AddInt64(&failed, 1)
					fmt.Printf("[%s] batch %d failed: %v\n", label, b, err)
				} else {
					n := atomic.AddInt64(&ok, 1)
					if n%50 == 0 || n == int64(numBatches) {
						fmt.Printf("[%s] progress %d/%d\n", label, n, numBatches)
					}
				}
			}
		}()
	}
	wg.Wait()

	fmt.Printf("✓ %s done: %d ok, %d failed, took %s\n", label, ok, failed, time.Since(start))
}

// newBatchRand seeds an independent rand source per batch so goroutines
// never share mutable rand state.
func newBatchRand(batchIdx int) *rand.Rand {
	return rand.New(rand.NewSource(time.Now().UnixNano() + int64(batchIdx)))
}

// ---------------------------------------------------------------------------
// Item: I_ID sequential 1..itemCount, I_PRICE uniform [100,10000]
// ---------------------------------------------------------------------------
func loadItems(client *sdk.ChainClient, itemCount, batchSize, goroutines int) {
	numBatches := ceilDiv(itemCount, batchSize)
	runBatches("Item", numBatches, goroutines, func(b int) error {
		start := b*batchSize + 1
		end := start + batchSize - 1
		if end > itemCount {
			end = itemCount
		}
		n := end - start + 1
		rng := newBatchRand(b)

		ids := make([]int64, n)
		prices := make([]int64, n)
		for i := 0; i < n; i++ {
			ids[i] = int64(start + i)
			prices[i] = randRange(rng, 100, 10000)
		}

		kvs := []*common.KeyValuePair{
			{Key: "i_ids", Value: []byte(csvInt64(ids))},
			{Key: "prices", Value: []byte(csvInt64(prices))},
		}
		return invoke(client, "load_item_batch", kvs)
	})
}

// ---------------------------------------------------------------------------
// Warehouse: W_ID sequential 1..W, W_TAX uniform [0,2000], W_YTD fixed 30000000
// ---------------------------------------------------------------------------
func loadWarehouses(client *sdk.ChainClient, warehouseCount, batchSize, goroutines int) {
	numBatches := ceilDiv(warehouseCount, batchSize)
	runBatches("Warehouse", numBatches, goroutines, func(b int) error {
		start := b*batchSize + 1
		end := start + batchSize - 1
		if end > warehouseCount {
			end = warehouseCount
		}
		n := end - start + 1
		rng := newBatchRand(b)

		wIds := make([]int64, n)
		taxes := make([]int64, n)
		ytds := make([]int64, n)
		for i := 0; i < n; i++ {
			wIds[i] = int64(start + i)
			taxes[i] = randRange(rng, 0, 2000)
			ytds[i] = 30000000
		}

		kvs := []*common.KeyValuePair{
			{Key: "w_ids", Value: []byte(csvInt64(wIds))},
			{Key: "taxes", Value: []byte(csvInt64(taxes))},
			{Key: "ytds", Value: []byte(csvInt64(ytds))},
		}
		return invoke(client, "load_warehouse_batch", kvs)
	})
}

// ---------------------------------------------------------------------------
// Stock: one row per (W_ID, I_ID) pair, S_QUANTITY uniform [10,100],
// S_YTD/S_ORDER_CNT/S_REMOTE_CNT all start at 0.
// ---------------------------------------------------------------------------
func loadStock(client *sdk.ChainClient, warehouseCount, itemCount, batchSize, goroutines int) {
	total := warehouseCount * itemCount
	numBatches := ceilDiv(total, batchSize)
	runBatches("Stock", numBatches, goroutines, func(b int) error {
		start := b * batchSize
		end := start + batchSize
		if end > total {
			end = total
		}
		n := end - start
		rng := newBatchRand(b)

		wIds := make([]int64, n)
		iIds := make([]int64, n)
		quantities := make([]int64, n)
		ytds := make([]int64, n)
		orderCnts := make([]int64, n)
		remoteCnts := make([]int64, n)
		for i := 0; i < n; i++ {
			idx := start + i
			wIds[i] = int64(idx/itemCount + 1)
			iIds[i] = int64(idx%itemCount + 1)
			quantities[i] = randRange(rng, 10, 100)
			ytds[i] = 0
			orderCnts[i] = 0
			remoteCnts[i] = 0
		}

		kvs := []*common.KeyValuePair{
			{Key: "w_ids", Value: []byte(csvInt64(wIds))},
			{Key: "i_ids", Value: []byte(csvInt64(iIds))},
			{Key: "quantities", Value: []byte(csvInt64(quantities))},
			{Key: "ytds", Value: []byte(csvInt64(ytds))},
			{Key: "order_cnts", Value: []byte(csvInt64(orderCnts))},
			{Key: "remote_cnts", Value: []byte(csvInt64(remoteCnts))},
		}
		return invoke(client, "load_stock_batch", kvs)
	})
}

// ---------------------------------------------------------------------------
// District: 10 (configurable) per warehouse, D_TAX uniform [0,2000],
// D_YTD fixed 3000000, D_NEXT_O_ID fixed 3001 (no pre-populated
// Order/History rows in this simplified schema, so the counter is just
// seeded directly at the official spec's post-load starting value).
// ---------------------------------------------------------------------------
func loadDistricts(client *sdk.ChainClient, warehouseCount, districtsPerWarehouse, batchSize, goroutines int) {
	total := warehouseCount * districtsPerWarehouse
	numBatches := ceilDiv(total, batchSize)
	runBatches("District", numBatches, goroutines, func(b int) error {
		start := b * batchSize
		end := start + batchSize
		if end > total {
			end = total
		}
		n := end - start
		rng := newBatchRand(b)

		wIds := make([]int64, n)
		dIds := make([]int64, n)
		taxes := make([]int64, n)
		ytds := make([]int64, n)
		nextOIds := make([]int64, n)
		for i := 0; i < n; i++ {
			idx := start + i
			wIds[i] = int64(idx/districtsPerWarehouse + 1)
			dIds[i] = int64(idx%districtsPerWarehouse + 1)
			taxes[i] = randRange(rng, 0, 2000)
			ytds[i] = 3000000
			nextOIds[i] = 3001
		}

		kvs := []*common.KeyValuePair{
			{Key: "w_ids", Value: []byte(csvInt64(wIds))},
			{Key: "d_ids", Value: []byte(csvInt64(dIds))},
			{Key: "taxes", Value: []byte(csvInt64(taxes))},
			{Key: "ytds", Value: []byte(csvInt64(ytds))},
			{Key: "next_o_ids", Value: []byte(csvInt64(nextOIds))},
		}
		return invoke(client, "load_district_batch", kvs)
	})
}

// ---------------------------------------------------------------------------
// Customer: customersPerDistrict per district, C_DISCOUNT uniform [0,5000],
// C_BALANCE fixed -1000, C_YTD_PAYMENT fixed 1000, C_PAYMENT_CNT fixed 1.
// ---------------------------------------------------------------------------
func loadCustomers(client *sdk.ChainClient, warehouseCount, districtsPerWarehouse, customersPerDistrict, batchSize, goroutines int) {
	perWarehouse := districtsPerWarehouse * customersPerDistrict
	total := warehouseCount * perWarehouse
	numBatches := ceilDiv(total, batchSize)
	runBatches("Customer", numBatches, goroutines, func(b int) error {
		start := b * batchSize
		end := start + batchSize
		if end > total {
			end = total
		}
		n := end - start
		rng := newBatchRand(b)

		wIds := make([]int64, n)
		dIds := make([]int64, n)
		cIds := make([]int64, n)
		discounts := make([]int64, n)
		balances := make([]int64, n)
		ytdPayments := make([]int64, n)
		paymentCnts := make([]int64, n)
		for i := 0; i < n; i++ {
			idx := start + i
			wIds[i] = int64(idx/perWarehouse + 1)
			rem := idx % perWarehouse
			dIds[i] = int64(rem/customersPerDistrict + 1)
			cIds[i] = int64(rem%customersPerDistrict + 1)
			discounts[i] = randRange(rng, 0, 5000)
			balances[i] = -1000
			ytdPayments[i] = 1000
			paymentCnts[i] = 1
		}

		kvs := []*common.KeyValuePair{
			{Key: "w_ids", Value: []byte(csvInt64(wIds))},
			{Key: "d_ids", Value: []byte(csvInt64(dIds))},
			{Key: "c_ids", Value: []byte(csvInt64(cIds))},
			{Key: "discounts", Value: []byte(csvInt64(discounts))},
			{Key: "balances", Value: []byte(csvInt64(balances))},
			{Key: "ytd_payments", Value: []byte(csvInt64(ytdPayments))},
			{Key: "payment_cnts", Value: []byte(csvInt64(paymentCnts))},
		}
		return invoke(client, "load_customer_batch", kvs)
	})
}
