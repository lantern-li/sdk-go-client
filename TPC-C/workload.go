package main

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"chainmaker.org/chainmaker/pb-go/v2/common"
	sdk "chainmaker.org/chainmaker/sdk-go/v2"
)

// Transaction mix: ~50% Payment, ~50% New-Order, per the official TPC-C
// terminal-level mix simplified down to just these two (no Order-Status/
// Delivery/Stock-Level here, matching this repo's read-write-conflict-only
// benchmarking goal).
const (
	paymentMixPct = 50

	// Payment: 85% local customer, 15% remote warehouse.
	paymentRemotePct = 15

	// New-Order: 1% of orders are intentionally invalid (unknown I_ID), exercising the abort path;
	newOrderAbortPct = 1

	//1% of order lines use a remote supplying warehouse.
	newOrderRemoteSupplyPct = 1

	olCntMin = 5
	olCntMax = 15

	qtyMin = 1
	qtyMax = 10

	hAmountMin = 100    // $1.00
	hAmountMax = 500000 // $5000.00
)

// workload-run counters, printed at the end.
var (
	wlTotal         int64
	wlPaymentOK     int64
	wlPaymentFail   int64
	wlNewOrderOK    int64
	wlNewOrderFail  int64
	wlAbortsFlagged int64 // New-Order txs the client intentionally flagged as invalid-item aborts
)

// nuRand implements the TPC-C "non-uniform random" function from the spec:
// NURand(A, x, y) = ((( random(0,A) | random(x,y) ) + C) % (y-x+1)) + x
// C is a constant chosen once per run and reused across all calls with the
// same A, per spec (here: one C for C_ID draws, one C for I_ID draws).
func nuRand(rng *rand.Rand, a, x, y, c int64) int64 {
	r1 := rng.Int63n(a + 1)
	r2 := x + rng.Int63n(y-x+1)
	return ((r1|r2)+c)%(y-x+1) + x
}

// genPayment builds the arguments for one Payment transaction per the spec:
// home W_ID/D_ID random, customer local 85% / remote 15% of the time.
func genPayment(rng *rand.Rand, w, districtsPerWarehouse, customersPerDistrict int, c1023 int64) (wID, dID, cwID, cdID, cID, amount int64) {
	wID = randRange(rng, 1, int64(w))
	dID = randRange(rng, 1, int64(districtsPerWarehouse))

	if w > 1 && rng.Intn(100) < paymentRemotePct {
		for {
			cwID = randRange(rng, 1, int64(w))
			if cwID != wID {
				break
			}
		}
		cdID = randRange(rng, 1, int64(districtsPerWarehouse))
	} else {
		cwID = wID
		cdID = dID
	}

	cID = nuRand(rng, 1023, 1, int64(customersPerDistrict), c1023)
	amount = randRange(rng, hAmountMin, hAmountMax)
	return
}

// genNewOrder builds the arguments for one New-Order transaction per the
// spec: O_L_CNT in [5,15], 1% of orders reference a nonexistent item
// (forced onto the last line) to exercise the abort path, and each line's
// supplying warehouse is remote 1% of the time.
func genNewOrder(rng *rand.Rand, w, districtsPerWarehouse, customersPerDistrict, items int, c1023, c8191 int64) (wID, dID, cID int64, iIDs, supplyWIDs, quantities []int64, isAbort bool) {
	wID = randRange(rng, 1, int64(w))
	dID = randRange(rng, 1, int64(districtsPerWarehouse))
	cID = nuRand(rng, 1023, 1, int64(customersPerDistrict), c1023)

	olCnt := int(randRange(rng, olCntMin, olCntMax))
	isAbort = rng.Intn(100) < newOrderAbortPct

	iIDs = make([]int64, olCnt)
	supplyWIDs = make([]int64, olCnt)
	quantities = make([]int64, olCnt)

	for i := 0; i < olCnt; i++ {
		iIDs[i] = nuRand(rng, 8191, 1, int64(items), c8191)

		if w > 1 && rng.Intn(100) < newOrderRemoteSupplyPct {
			for {
				sw := randRange(rng, 1, int64(w))
				if sw != wID {
					supplyWIDs[i] = sw
					break
				}
			}
		} else {
			supplyWIDs[i] = wID
		}

		quantities[i] = randRange(rng, qtyMin, qtyMax)
	}

	if isAbort {
		// Force an item id that was never loaded (loader.go only populates
		// 1..items), so the contract's item lookup fails and the whole tx
		// aborts, per spec's ~1% invalid-item rollback case.
		iIDs[olCnt-1] = int64(items) + 1
	}
	return
}

// runWorkload fires a mix of Payment/New-Order transactions at the deployed
// contract using a fixed goroutine pool, async invokes (max throughput,
// matching this repo's smallbank perf-test convention), until txCount total
// transactions have been sent.
func runWorkload(client *sdk.ChainClient, w, districtsPerWarehouse, customersPerDistrict, items, txCount, goroutines int) {
	if goroutines < 1 {
		goroutines = 1
	}

	fmt.Println("\n==================== TPC-C Workload ====================")
	fmt.Printf("Configuration:\n")
	fmt.Printf("  - Warehouses (W): %d\n", w)
	fmt.Printf("  - Districts/Warehouse: %d\n", districtsPerWarehouse)
	fmt.Printf("  - Customers/District: %d\n", customersPerDistrict)
	fmt.Printf("  - Items: %d\n", items)
	fmt.Printf("  - Transaction Count: %d\n", txCount)
	fmt.Printf("  - Goroutines: %d\n", goroutines)
	fmt.Printf("  - Mix: %d%% Payment / %d%% New-Order\n", paymentMixPct, 100-paymentMixPct)
	fmt.Println("==========================================================")

	seedRng := rand.New(rand.NewSource(time.Now().UnixNano()))
	c1023 := seedRng.Int63n(1024)
	c8191 := seedRng.Int63n(8192)

	var wg sync.WaitGroup
	start := time.Now()
	remaining := int64(txCount)

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(time.Now().UnixNano() + int64(workerID)))

			for atomic.AddInt64(&remaining, -1) >= 0 {
				atomic.AddInt64(&wlTotal, 1)

				if rng.Intn(100) < paymentMixPct {
					sendPayment(client, rng, w, districtsPerWarehouse, customersPerDistrict, c1023)
				} else {
					sendNewOrder(client, rng, w, districtsPerWarehouse, customersPerDistrict, items, c1023, c8191)
				}
			}
		}(g)
	}
	wg.Wait()

	elapsed := time.Since(start)
	fmt.Println("\n==================== Workload Results ====================")
	fmt.Printf("Elapsed: %s\n", elapsed)
	fmt.Printf("Total sent: %d (%.1f tx/s)\n", wlTotal, float64(wlTotal)/elapsed.Seconds())
	fmt.Printf("Payment:   ok=%d fail=%d\n", wlPaymentOK, wlPaymentFail)
	fmt.Printf("New-Order: ok=%d fail=%d (client-flagged aborts: %d)\n", wlNewOrderOK, wlNewOrderFail, wlAbortsFlagged)
	fmt.Println("=============================================================")
	// comment: 这里的ok/fail 只反映"节点是否收进了交易池"，与链上实际的执行结果无关。
}

func sendPayment(client *sdk.ChainClient, rng *rand.Rand, w, districtsPerWarehouse, customersPerDistrict int, c1023 int64) {
	wID, dID, cwID, cdID, cID, amount := genPayment(rng, w, districtsPerWarehouse, customersPerDistrict, c1023)

	kvs := []*common.KeyValuePair{
		{Key: "w_id", Value: []byte(fmt.Sprintf("%d", wID))},
		{Key: "d_id", Value: []byte(fmt.Sprintf("%d", dID))},
		{Key: "c_w_id", Value: []byte(fmt.Sprintf("%d", cwID))},
		{Key: "c_d_id", Value: []byte(fmt.Sprintf("%d", cdID))},
		{Key: "c_id", Value: []byte(fmt.Sprintf("%d", cID))},
		{Key: "h_amount", Value: []byte(fmt.Sprintf("%d", amount))},
	}

	// Async (no sync result wait): this is a throughput/concurrency-control
	// benchmark, not a data-loading step, so we don't block on commit.
	_, err := client.InvokeContract(*contractName, "payment", "", kvs, -1, false)
	if err != nil {
		atomic.AddInt64(&wlPaymentFail, 1)
	} else {
		atomic.AddInt64(&wlPaymentOK, 1)
	}
}

func sendNewOrder(client *sdk.ChainClient, rng *rand.Rand, w, districtsPerWarehouse, customersPerDistrict, items int, c1023, c8191 int64) {
	wID, dID, cID, iIDs, supplyWIDs, quantities, isAbort := genNewOrder(rng, w, districtsPerWarehouse, customersPerDistrict, items, c1023, c8191)

	kvs := []*common.KeyValuePair{
		{Key: "w_id", Value: []byte(fmt.Sprintf("%d", wID))},
		{Key: "d_id", Value: []byte(fmt.Sprintf("%d", dID))},
		{Key: "c_id", Value: []byte(fmt.Sprintf("%d", cID))},
		{Key: "i_ids", Value: []byte(csvInt64(iIDs))},
		{Key: "supply_w_ids", Value: []byte(csvInt64(supplyWIDs))},
		{Key: "quantities", Value: []byte(csvInt64(quantities))},
	}

	if isAbort {
		atomic.AddInt64(&wlAbortsFlagged, 1)
	}

	_, err := client.InvokeContract(*contractName, "new_order", "", kvs, -1, false)
	if err != nil {
		atomic.AddInt64(&wlNewOrderFail, 1)
	} else {
		atomic.AddInt64(&wlNewOrderOK, 1)
	}
}
