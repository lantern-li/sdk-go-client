# Vendor
This repository vendors its Go dependencies under `vendor/` for reproducible/offline builds.
When using YCSB or SMALLBANK to send transactions, you must add the `-mod=vendor` flag to your Go run commands to use the vendored dependencies.

# Note 
Before sending transactions, please configure the target machine's IP address in `config/sdk_config.yml`. Please locate the `node_addr` field, update the `127.0.0.1` address while keeping the default port `12301`.

# Send YCSB Workload
## Quick Start
To get started quickly, run the following command to send a YCSB transaction workload:
```bash
cd sdk-go-client/
go run -mod=vendor ./ycsb -dist zipfian -records 1000000 -txcount 500000 -skew 0.1 -goroutines 20 -ratio 5:5
```
- `dist`: the key access distribution. Use `zipfian` for skewed access; `uniform` for uniform access. **`-skew` is only required for `zipfian` and should be omitted when using `uniform`.**
- `records`: the size of the key space.
- `txcount`: the total number of transactions sent to the test nodes.
- `skew`: the Zipfian skew factor controlling the contention degree of key access.
- `goroutines`: the number of concurrent client worker goroutines that issue transactions in parallel.
- `ratio`: the read and write operation count within a single transaction. Each transaction contains 10 operations in total:
    - `2:8`: 2 read operations and 8 write operations per transaction (write-heavy)
    - `5:5`: 5 read operations and 5 write operations per transaction (read-write balanced)
    - `8:2`: 8 read operations and 2 write operations per transaction (read-heavy)

# Send SMALLBANK Workload
## Quick Start
To get started quickly, run the following command to send a Smallbank transaction workload:
```bash
cd sdk-go-client/
go run -mod=vendor smallbank/*.go -accounts 100000 -createAccountGoroutines 5 -goroutines 25 -txcount 500000 -dist zipfian -zipf 0.1
```
- `accounts`: the total number of customer accounts in the Smallbank.
- `createAccountGoroutines`: the number of concurrent goroutines used to pre-create accounts before transaction benchmarking.
- `goroutines`: the number of parallel client worker goroutines that issue Smallbank transactions concurrently.
- `txcount`: the total number of Smallbank transactions sent to the test nodes.
- `dist`: the key access distribution, supporting `zipfian` (skewed) and `uniform`. **`-zipf` is only required for `zipfian` and should be omitted when using `uniform`.**
- `zipf`: the Zipfian skew factor controlling the contention degree of account access.
**Note**: The value of -createAccountGoroutines should be kept relatively low to ensure all accounts are created successfully.
