// Command tpcc-init populates a ChainMaker tpcc contract with the initial
// TPC-C benchmark dataset: Item, Warehouse, Stock, District, Customer.
//
// New-Order/Payment transaction-mix generation (NURand skew, 85/15 payment
// locality split, etc.) is a separate client, not part of this tool.
package main

import (
	"flag"
	"fmt"
	"log"
	"strings"
	"time"

	"chainmaker.org/chainmaker/pb-go/v2/common"
	sdk "chainmaker.org/chainmaker/sdk-go/v2"
)

var (
	warehouses            = flag.Int("warehouses", 4, "Number of warehouses (W)")
	items                 = flag.Int("items", 100000, "Number of items (global, official TPC-C scale)")
	districtsPerWarehouse = flag.Int("districtsPerWarehouse", 10, "Districts per warehouse")
	customersPerDistrict  = flag.Int("customersPerDistrict", 3000, "Customers per district")
	batchSize             = flag.Int("batchSize", 1000, "Rows per load_*_batch transaction")
	goroutines            = flag.Int("goroutines", 5, "Concurrent goroutines per table load")
	sdkConfigPath         = flag.String("sdkConfig", "./config/sdk_config.yml", "Path to chain client SDK config")
	contractType          = flag.String("contractType", "tpcc_row", `Which contract wasm to use when -wasmPath is not set: "tpcc" (field-level) or "tpcc_row" (row-level)`)
	wasmPath              = flag.String("wasmPath", "", "Path to the contract wasm (default: ./config/<contractType>.wasm)")
	contractName          = flag.String("contractName", "tpcc_contract", "Contract name to deploy/invoke")
	contractVersion       = flag.String("contractVersion", "1.0.0", "Contract version to deploy")
	verify                = flag.Bool("verify", true, "Spot-check a few rows per table via query_* after loading")

	mode               = flag.String("mode", "init", "Run mode: init (load data), workload (Payment/New-Order mix), or both")
	txCount            = flag.Int("txCount", 100000, "Number of transactions to send in workload mode")
	workloadGoroutines = flag.Int("workloadGoroutines", 20, "Concurrent goroutines for workload mode")
)

const createContractTimeout = 5

func main() {
	flag.Parse()

	if *wasmPath == "" {
		switch *contractType {
		case "tpcc":
			*wasmPath = "./config/tpcc.wasm"
		case "tpcc_row":
			*wasmPath = "./config/tpcc_row.wasm"
		default:
			log.Fatalf("unknown -contractType %q, expected \"tpcc\" or \"tpcc_row\"", *contractType)
		}
	}

	fmt.Println("==================== TPC-C Data Init ====================")
	fmt.Printf("Configuration:\n")
	fmt.Printf("  - Warehouses (W): %d\n", *warehouses)
	fmt.Printf("  - Items: %d\n", *items)
	fmt.Printf("  - Districts/Warehouse: %d\n", *districtsPerWarehouse)
	fmt.Printf("  - Customers/District: %d\n", *customersPerDistrict)
	fmt.Printf("  - Stock rows: %d\n", *warehouses**items)
	fmt.Printf("  - Customer rows: %d\n", *warehouses**districtsPerWarehouse**customersPerDistrict)
	fmt.Printf("  - Batch Size: %d\n", *batchSize)
	fmt.Printf("  - Goroutines: %d\n", *goroutines)
	fmt.Println("===========================================================")

	client, err := sdk.NewChainClient(
		sdk.WithConfPath(*sdkConfigPath),
	)
	panicErr(err)

	ensureContractDeployed(client)

	if *mode == "init" || *mode == "both" {
		start := time.Now()

		loadItems(client, *items, *batchSize, *goroutines)
		loadWarehouses(client, *warehouses, *batchSize, *goroutines)
		loadStock(client, *warehouses, *items, *batchSize, *goroutines)
		loadDistricts(client, *warehouses, *districtsPerWarehouse, *batchSize, *goroutines)
		loadCustomers(client, *warehouses, *districtsPerWarehouse, *customersPerDistrict, *batchSize, *goroutines)

		fmt.Printf("\n==================== Load complete in %s ====================\n", time.Since(start))

		if *verify {
			runVerify(client)
		}
	}

	if *mode == "workload" || *mode == "both" {
		runWorkload(client, *warehouses, *districtsPerWarehouse, *customersPerDistrict, *items, *txCount, *workloadGoroutines)
	}
}

func ensureContractDeployed(client *sdk.ChainClient) {
	fmt.Println("\n==================== Checking Contract ====================")
	contract, err := client.GetContractInfo(*contractName)
	if err != nil {
		if strings.Contains(err.Error(), "contract not exist") {
			fmt.Printf("Contract [%s] does not exist, deploying...\n", *contractName)
			deployContract(client)
		} else {
			panicErr(err)
		}
	} else {
		fmt.Printf("Contract already exists: %s (version: %s)\n", contract.Name, contract.Version)
	}
}

func deployContract(client *sdk.ChainClient) {
	createPayload, err := client.CreateContractCreatePayload(
		*contractName,
		*contractVersion,
		*wasmPath,
		common.RuntimeType_WASMER,
		[]*common.KeyValuePair{},
	)
	panicErr(err)

	resp, err := client.SendContractManageRequest(createPayload, nil, createContractTimeout, true)
	panicErr(err)

	fmt.Printf("✓ Contract deployed successfully!\n")
	fmt.Printf("  - Block Height: %d\n", resp.TxBlockHeight)
	fmt.Printf("  - Tx ID: %s\n", resp.TxId)
}

func panicErr(err error) {
	if err != nil {
		log.Fatalln(err)
	}
}

// runVerify spot-checks the first and last row of each table via the
// contract's read-only query_* methods, printing the raw JSON so obviously
// wrong ranges/fields are caught right after a load instead of surfacing
// later as confusing New-Order/Payment failures.
func runVerify(client *sdk.ChainClient) {
	fmt.Println("\n==================== Verifying ====================")

	query(client, "query_item", kv("i_id", 1))
	query(client, "query_item", kv("i_id", int64(*items)))

	query(client, "query_warehouse", kv("w_id", 1))
	query(client, "query_warehouse", kv("w_id", int64(*warehouses)))

	query(client, "query_stock", kv("w_id", 1), kv("i_id", 1))
	query(client, "query_stock", kv("w_id", int64(*warehouses)), kv("i_id", int64(*items)))

	query(client, "query_district", kv("w_id", 1), kv("d_id", 1))
	query(client, "query_district", kv("w_id", int64(*warehouses)), kv("d_id", int64(*districtsPerWarehouse)))

	query(client, "query_customer", kv("w_id", 1), kv("d_id", 1), kv("c_id", 1))
	query(client, "query_customer",
		kv("w_id", int64(*warehouses)),
		kv("d_id", int64(*districtsPerWarehouse)),
		kv("c_id", int64(*customersPerDistrict)),
	)
}

func kv(key string, val int64) *common.KeyValuePair {
	return &common.KeyValuePair{Key: key, Value: []byte(fmt.Sprintf("%d", val))}
}

func query(client *sdk.ChainClient, method string, kvs ...*common.KeyValuePair) {
	resp, err := client.QueryContract(*contractName, method, kvs, -1)
	if err != nil {
		fmt.Printf("[%s] query failed: %v\n", method, err)
		return
	}
	if resp.Code != common.TxStatusCode_SUCCESS {
		fmt.Printf("[%s] code=%d msg=%s\n", method, resp.Code, resp.Message)
		return
	}
	fmt.Printf("[%s] %s\n", method, string(resp.ContractResult.GetResult()))
}
