# GBL Cloud Alibaba Seata

The `github.com/gblgo/cloud-alibaba/seata` module uses the [Apache Seata Go SDK](https://github.com/apache/incubator-seata-go/tree/v2.2.0) v2.2.0. Seata Server coordinates global transactions. The SDK manages MySQL and PostgreSQL AT/XA resources, TCC actions and Saga state machines, registers branches and handles the second phase. GBL loads the configuration at startup and propagates the transaction identifier (XID) through the request context and declarative HTTP clients.

## Setup

Import the module in your Go application and keep `gbl.Run()` as the entry point. Boot initializes Seata when `gbl.cloud.seata.enabled` is true. The following `application.yaml` fragment configures the service that starts the transaction.

```yaml
gbl:
  cloud:
    seata:
      enabled: true
      config: seata.yaml
      timeout: 15s
      mysql-dsn: ""
      participants: [stock-service]
```

* `config` points to the SDK configuration file. Relative paths resolve from the working directory. The [order service](https://github.com/lutme/examples/blob/main/microservices/seata/order-service/seata.yaml) uses `registry.type: file` to connect directly to the transaction coordinator (TC).
* `timeout` sets the global transaction timeout and defaults to 30 seconds. The initiating request's deadline and cancellation also apply to the business logic. The SDK completes the transaction using its own RPC timeouts and retry settings.
* Create an [undo_log table for MySQL](https://github.com/lutme/examples/blob/main/microservices/seata/undo_log.sql) in each database that participates in AT mode. For a shared data source, set `GBL_DATASOURCE_DSN` and remove `mysql-dsn` from the example. Without a shared data source, the legacy `GBL_CLOUD_SEATA_MYSQL_DSN` setting can supply a dedicated pool for `seata.Branch`. A service that only starts transactions can omit the data source.
* `participants` lists the downstream services that receive the SDK's `TX_XID` header automatically. Enable `accept-xid: true` only on trusted internal services. Public entry points ignore incoming XIDs by default. Participants must authenticate the caller before writing to the database. An XID alone does not prove the caller's identity.

## Choose a transaction mode

Set `gbl.cloud.seata.mode` before startup. Keep `enabled: true` and `config: seata.yaml`. The default is `at`. Restart the service after a change.

| Mode | Use case | Integration |
| --- | --- | --- |
| `at` | Short transactions with reversible SQL writes | Use `mysql` or `pgx` and install `undo_log` in each participating database |
| `xa` | Databases with prepared transactions that can hold locks through phase two | Use `mysql` or `pgx`. No undo table is needed |
| `tcc` | Business-defined reservation, confirmation and release | Declare an action with `@TCC` and call `seata.Try` in a global transaction |
| `saga` | Long workflows with independently committed steps | Configure forward and compensating tasks in the SDK's JSON state machine |

### PostgreSQL AT and XA

```yaml
gbl:
  datasource:
    enabled: true
    driver: pgx
    dsn: ""
  cloud:
    seata:
      enabled: true
      config: seata.yaml
      mode: at
```

Supply `GBL_DATASOURCE_DSN`. For GORM, import `_ "github.com/gblgo/contrib/orm/gorm/postgres"`. Only the default primary uses the SDK's AT or XA driver. For a standalone `seata.Branch` pool, disable the shared datasource and set exactly one of `cloud.seata.postgres-dsn` and `cloud.seata.mysql-dsn`.

- PostgreSQL AT uses [undo_log-postgres.sql](https://github.com/gblgo/examples/blob/main/microservices/seata/undo_log-postgres.sql). The Seata Go v2.2.0 AT parser rejects some GORM statements containing double-quoted identifiers. The example uses parameterized `@Insert` and `@Update` with simple lowercase names. Use `$1` and `$2` for native PostgreSQL placeholders. Propagate unsupported SQL errors to the transaction boundary.
- For XA, set `mode: xa` in both services. Configure PostgreSQL `max_prepared_transactions` for the expected number of prepared branches. Use XA-capable InnoDB tables for MySQL. Reconcile uncertain outcomes with the coordinator and `pg_prepared_xacts` or `XA RECOVER` before retrying an order.

The examples set `gbl.server.write-timeout: 45s` to allow for delayed coordinator replies and SDK retries. After a disconnect or an uncertain outcome, reconcile the original order with the TC before retrying.

### TCC reservations and confirmation

Place `// @TCC("inventory.reserve")` on a non-generic struct. The CLI generates `seata.RegisterTCC("inventory.reserve", new(inventory))`. To inject dependencies, register the instance yourself before startup. Use one registration method and a unique action name. The CLI also imports scanned subpackages that only declare actions. The struct may be package-private.

```go
type reservation struct {
    OrderId string `tccParam:"orderId"`
}

// @GlobalTransactional
func reserve(id string) error {
    return seata.Try("inventory.reserve", reservation{OrderId: id})
}
```

The [TCC example](https://github.com/gblgo/examples/tree/main/microservices/seata/tcc-service) implements `Prepare(context.Context, any) (bool, error)`, plus `Commit` and `Rollback` with `*seata.BusinessActionContext` as their second argument. These correspond to Try, Confirm and Cancel. Use `seata.CurrentAction(ctx)` during preparation and read tagged values from `ActionContext["orderId"]` in phase two. Returning `false` or an error signals failure. Callbacks may run again or on another process. Use durable, idempotent branch records and handle cancellation before preparation and late reservations. Business code owns local writes and compensation.

### Saga workflows and compensation

```yaml
gbl:
  cloud:
    seata:
      enabled: true
      config: seata.yaml
      mode: saga
      saga-resources: [checkout.json]
```

Bind the local service with `seata.RegisterSagaService("checkout", receiver)` before `gbl.Run()`. Call `seata.StartSaga("Checkout", "", orderId, map[string]any{"orderId": orderId})` with an empty tenant to use the SDK default. Start Saga independently of `@GlobalTransactional`. Load trusted definitions only and keep secrets out of task inputs and workflow files.

The [checkout workflow](https://github.com/gblgo/examples/tree/main/microservices/seata/saga-service) reserves stock first. If payment fails, `Catch` routes to `CompensationTrigger` and the SDK calls `Release`. Check the error and the returned instance's `Status()` and `CompensationStatus()` when available. We observed `UN/FA` in v2.2.0 with the default in-memory configuration even after a successful release. GBL preserves the SDK status. The example checks the reservation record before reporting a release.

Default storage cannot recover instances after a restart. Set `saga-config` to a native engine configuration, initialize the SDK state tables and enable persistent storage. Use `seata.ForwardSaga(instanceId, params)` or `seata.CompensateSaga(instanceId, params)` only for reloadable instances. Verify durability, restart recovery and idempotency in your own deployment.

#### Persistent Saga and TC acknowledgements

The [Saga example](https://github.com/gblgo/examples/tree/main/microservices/seata/saga-service) includes a `persistent` profile. Apply `schema-mysql.sql` to a separate MySQL database, copy `saga-store.yaml.example` to a protected location, set `store_dsn` and point `GBL_CLOUD_SEATA_SAGA_CONFIG` to that copy. Run `gbl run . --gbl.profiles.active=persistent`. Use `transport.protocol: seata`, enable `store_enabled`, `tc_enabled` and `saga_branch_register_enable`, and set `"Persist": true` on the workflow. The SDK also loads a working-directory `config.yaml`, which can override these settings.

The v2.2.0 high-level `GlobalReport` is a stub. The adapter uses the official transaction template extension point, `GlobalReportRequest`, SDK codecs and the existing Getty connection. On a missing acknowledgement, check `errors.Is(err, seata.ErrOutcome)` and reconcile with the TC and business records. The persistent workflow explicitly routes `Catch → Release → Rejected` in JSON. A declined payment leaves the workflow at `FA` and the release task at `SU`. This avoids the incorrect `CompensationTrigger` status and coordinator retries observed with this version. The example persists workflow history while inventory remains in memory.

## Seata Raft

The Seata module pins Apache Getty at `v1.5.1-0.20261122055653-5f05b9f9f48f`
for the [connection state race fix](https://github.com/apache/dubbo-getty/commit/5ee73b0).
With Getty 1.5.0, closing a session during an election can copy packet
counters while a reader updates them. Keep the fix when overriding
dependencies and rebuild the application after upgrading.

Follow the [official Raft deployment guide](https://seata.apache.org/docs/ops/deploy-server-raft/) to provision three Seata servers with the same Raft group. The [order and stock services](https://github.com/gblgo/examples/tree/main/microservices/seata) each use their own `seata-cluster.yaml`. Keep a distinct `application-id` for each service, map both transaction groups to the same Raft group and point `gbl.cloud.seata.config` at this file.

Seata Go v2.2.0 uses comma-separated TC metadata endpoints in `registry.raft.server-addr`. For Seata Server 2.6.0 use its HTTP metadata ports, normally the transaction ports. The Raft peer ports belong in the server configuration. Configure `registry.naming-server` with the NamingServer login endpoint and credentials for the metadata token. Mount a protected copy of the SDK file with the credentials filled in. Keep secrets out of source control.

```yaml
seata:
  application-id: order-service
  tx-service-group: gbl_tx_group
  registry:
    type: raft
    raft:
      server-addr: "127.0.0.1:8091,127.0.0.1:8092,127.0.0.1:8093"
    naming-server:
      server-addr: "127.0.0.1:8081"
      username: ""
      password: ""
  service:
    vgroup-mapping:
      gbl_tx_group: default
  transport:
    protocol: seata
```

Start each service with `gbl run . --gbl.profiles.active=cluster`. The SDK handles discovery and connection updates. When it reports a new leader, GBL asks the SDK's resource manager to register cached AT, XA, TCC and Saga resources there. Check for the registration log in both services before sending a new order. Transactions and trusted inbound XID branches stay on the default MySQL or PostgreSQL primary.

After an election each cached resource needs an affirmative RM registration response. A missing or negative reply keeps readiness false and blocks new global transactions, SQL branches, TCC attempts and Saga starts. Compensation and forward recovery remain available. GBL retries registration after one second, doubling the delay to a maximum of 30 seconds. A new election or shutdown cancels the pending retry. No business transaction is replayed.

Boot readiness checks the SDK's metadata and resource registration state. It cannot prove quorum or the outcome of an interrupted transaction. Reconcile uncertain orders before retrying. Single-TC `file` mode still works. GBL rejects multiple static addresses for branch participants on this SDK version because phase-two replies can reach the wrong TC.

In a three-node Seata Server 2.6.0 drill, the leader stopped after TCC
Prepare and before the final decision. The new leader recovered the open
transaction as `RollbackRetrying`. The caller received `ErrOutcome` even
when it requested a commit, and the resource manager received Rollback.
Keep the resource manager available for recovery. Record the business key
and XID during the transaction and check the final state before retrying.
This observation depends on when the leader stops. A commit may already
have taken effect if the leader stopped after the decision.

**Before starting clients**, verify that all three TCs report the same term, leader and set of metadata endpoints. On cold start a leader can be visible before the followers. In a reproduced early shutdown, Seata Go v2.2.0 continued polling the stopped leader because the initial snapshot contained only its address. The [local PowerShell check](https://github.com/gblgo/examples/blob/main/microservices/seata/verify-raft.ps1) reads the official metadata API before client startup. For remote deployments check the same conditions via your authenticated control plane.

### Verify each transaction mode after election

Use `GBL_CLOUD_SEATA_CONFIG` to select the protected Raft configuration for each [example service](https://github.com/gblgo/examples/tree/main/microservices/seata). Keep its existing profile for PostgreSQL AT, PostgreSQL XA, MySQL XA or persistent Saga. TCC needs no additional profile. Wait for `Branch resources registered after a Raft leader change` on each resource manager before submitting new work.

With Seata 2.6.0, NamingServer and Seata Go v2.2.0, all eight service processes re-registered through two leader changes without restarting. The former leader rejoined as a follower before the second outage. PostgreSQL AT and both XA pairs each retained orders 1, 3 and 5 with stock 4. Both AT undo logs drained. Each XA pair then rejected orders 7–10 and committed order 11, leaving stock 3. `XA RECOVER` and `pg_prepared_xacts` showed no prepared branches. The same rollback sequence passed with the stock service using a standalone `seata.Branch` pool for each database.

Seata Go v2.2.0 can retain a rollback flag when an XA connection is reused. In the MySQL drill, repeated rollbacks left a branch `ACTIVE` and the next order returned 503. For `mode: xa`, GBL retires each connection on return to the shared default primary pool or standalone Seata pool. This overrides the idle count and lifetime for that pool and adds connection setup cost. The open connection limit still applies. A checked-out transaction keeps its connection. Replicas, named sources and other modes retain their pool settings.

TCC confirmed odd orders and cancelled even ones. Persistent Saga recorded successful payments and released declined reservations. Verify `Saga release` and `Saga report acknowledged by TC` together. In this run the compensation column was NULL even after release. This first exercise sent new requests before and after election.

### Leader loss during a transaction

With three Seata 2.6.0 TCs and Seata Go v2.2.0, the MySQL and PostgreSQL AT and XA services completed both branches before the leader stopped. Each HTTP 503 left the outcome unconfirmed. All four transactions rolled back. A second run stopped both services before the decision and changed the leader while they were down. Each pair still had two pending branches before restart. After restart, both AT undo tables drained, `XA RECOVER` and `pg_prepared_xacts` were empty, and new orders could commit or roll back.

Seata Go can select an offline metadata address on cold start. If a TC is known to be down, validate the two surviving endpoints with the [recovery check](https://github.com/gblgo/examples/tree/main/microservices/seata) and put the resulting `server-addr` in a protected copy of the client config. Keep all three server peers configured. Restore the full client list after the three views agree. Reconcile the original order and both databases before retrying.

### TCC and Saga after a process restart

The [TCC and Saga demos](https://github.com/gblgo/examples/tree/main/microservices/seata) keep business reservations in memory. This separate crash drill used durable MySQL reservation records and the SDK's MySQL Saga store. TCC received the cancellation callback after restart and released the original reservation. Reloading a completed Saga via `ForwardSaga` preserved its two step records without repeating the demo payment.

**Interrupted Saga compensation did not pass with Seata Go v2.2.0.** The process stopped after `Reserve` succeeded, with `Pay` running. After 60 seconds of SDK retries, explicit compensation still returned a recovery conflict. The workflow stayed at `RU` and the reservation remained held. Reconcile the payment provider, reservation, state history and TC before intervening. Never replay a payment solely because a call failed or clear a recovery lock by hand.

## GORM and declarative transactions

Enable Seata alongside the [GORM configuration](https://github.com/lutme/contrib/blob/main/orm/gorm/README.md). Use `driver: mysql` or `driver: pgx`. Boot opens the shared pool with the Seata AT or XA driver, and GORM, mappers and `seata.DB()` reuse it. If the application does not reference Seata directly, add `import _ "github.com/gblgo/cloud-alibaba/seata"`. Build with the matching GBL CLI.

```go
// MySQL example. For PostgreSQL AT use the parameterized OrderMapper in the example.
var orders orm.BaseMapper[Order, int64]

// @GlobalTransactional(timeout="15s")
func placeOrder(id int64, quantity int) error {
    if err := orders.Insert(&Order{Id: id, Quantity: quantity}); err != nil {
        return err
    }
    return stock.Deduct(quantity)
}
```

`@GlobalTransactional` uses the configured timeout by default. An explicit timeout must be between 1 second and 2,147,483,647 milliseconds. Synchronous calls reuse the current XID. If the final return value is a non-nil `error`, the initiator requests a rollback. On panic, the generated wrapper lets the SDK handle rollback and then panics again with the original value. The legacy `seata.Global` API converts a panic to an error.

Start the global transaction at the outermost level. Use `@Transactional` inside it to group local writes in one service. You cannot start a new global transaction inside an active local transaction. Participants should verify the caller and XID and report failures to the initiator. Both direct GORM operations and custom SQL must stay within the SQL subset supported by Seata AT.

**Protect database credentials in logs.** SDK v2.2.0 uses the DSN without its query parameters as the resource identifier. This can expose credentials in client and TC logs. Use a dedicated database account with minimal privileges, restrict access to logs and the TC data directory, and redact sensitive values.

## Programmatic transactions

```go
func placeOrder(id int64, quantity int) error {
    return seata.Global("place-order", func() error {
        if err := seata.Branch(func(tx *sql.Tx) error {
            _, err := tx.Exec("INSERT INTO purchase_order (id, quantity) VALUES (?, ?)", id, quantity)
            return err
        }); err != nil {
            return err
        }
        return stock.Deduct(quantity)
    })
}
```

`Global` calls the SDK's `tm.WithGlobalTx` with REQUIRED propagation. Nested synchronous calls join the current transaction. Only the initiator decides whether to commit or roll back. Return downstream errors to the outer callback. If you receive `ErrOutcome`, check the final state in the TC and the business databases before retrying.

`Branch` starts a local transaction under the current XID using the configured SDK AT or XA driver. Keep the callback limited to local SQL. It returns `ErrMissingXId` if no global transaction is active. For regular reads, use the shared pool from `seata.DB()`. AT covers supported SQL executed through the Seata data source with the correct transaction context. External API calls, independent ORM connections and published messages do not roll back automatically.

Read the current identifier with `seata.XId()`. Generated synchronous `@Client` proxies use the current context automatically. Passing a fresh `context.Background()` or starting a detached task loses the global transaction context. Complete all branches before the transaction callback returns.

The SDK uses a process-wide singleton. Restart the service to load SDK configuration changes. Boot releases pools owned by the adapter during shutdown. The SDK's background communication stops when the process exits. Health checks cover local initialization and configured data sources. Run a real transaction to verify end-to-end TC connectivity.

The [order and stock example](https://github.com/lutme/examples/blob/main/microservices/seata/README.md) tests commits, rollbacks, duplicate orders, lost acknowledgments and initiator crashes across two databases.
