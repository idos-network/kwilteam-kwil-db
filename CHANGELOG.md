# Changelog

Changes in the idOS fork of kwil-db (`idos-network/kwilteam-kwil-db`). The fork
branched from upstream `trufnetwork/kwil-db` at `01b86388` (upstream #1674,
version 0.10.1). Upstream history before that point isn't listed here.

## Versioning

- One version covers the repository. It's set in `version/version.go`
  (`kwilVersion`) and tagged on the merge commit in `main`:
  - `vX.Y.Z` for the root module (`github.com/trufnetwork/kwil-db`)
  - `core/vX.Y.Z` for the core module (`github.com/trufnetwork/kwil-db/core`)
- Tags exist only so Go can resolve them. There are no GitHub releases.
- `idos-kgw/idos-kwild/go.mod` consumes the modules through `replace`:

  ```
  replace github.com/trufnetwork/kwil-db => github.com/idos-network/kwilteam-kwil-db vX.Y.Z
  replace github.com/trufnetwork/kwil-db/core => github.com/idos-network/kwilteam-kwil-db/core vX.Y.Z
  ```

- Before 1.0, bump the minor version for changes to consensus, block execution,
  stored state or the Go API, and the patch version for other fixes.
- Add each merged PR to `Unreleased`. When you cut a version, rename that section,
  bump `kwilVersion`, merge, and then tag.

## Unreleased

### Changed

- Block execution checks the chain ID of every transaction in a block, as the
  mempool does, instead of relying on the check of the node that admitted it. A
  transaction signed for another chain fails with `CodeWrongChain` and isn't
  executed; the rest of the block still runs. Before, a proposer could include
  a transaction a user signed for another chain (for example a testnet) and
  every validator executed it. (#60, IDOS-143)
- A transaction with an empty chain ID is rejected like one signed for another
  chain, by the mempool and by block execution: `CodeWrongChain`, `wrong chain
  ID: transaction has no chain ID`. Before, the check was skipped when the
  chain ID was empty, so a transaction signed without one was valid on every
  chain. The node signs its own transactions with this chain's ID, and the Go
  client takes the node's chain ID when none is configured. A genesis without
  `chain_id` now fails the startup checks. (#75, IDOS-114)

  Both entries change block execution, with no activation height. Upgrade all
  validators at the same time: older nodes still admit a transaction with an
  empty chain ID to their mempool, so while versions are mixed anyone can get
  one into a block, and upgraded and older validators then compute different
  app hashes. A node replaying blocks from before the upgrade fails such a
  transaction if one was executed then, gets a different app hash and halts;
  start new nodes from a snapshot taken after the upgrade.
- The app hash covers the vote store (`kwild_voting`): the resolutions, votes,
  voters and processed resolution IDs that block execution writes. Its row
  changes go into the changeset hash with those of the user namespaces. The
  changesets that a network migration copies still carry the user namespaces
  only. Before, these writes were left out of the app hash, so a node whose
  vote store had diverged (a local fault, a bad snapshot) agreed on the app
  hash until the difference reached hashed state, for example when a
  resolution was approved on one node and not on another. A resolution that
  expired unnoticed never surfaced it. Now the first block that writes the
  diverging rows gets a different app hash. (#78, IDOS-25)

  This changes the app hash of every block that writes to the vote store, with
  no activation height: a validator vote or vote body, a validator join, leave
  or removal, a resolution that is approved or expires. Upgrade all validators
  at the same height; mixed versions disagree on the first such block. A node
  replaying blocks from before the upgrade (block sync from genesis, for
  example) gets a different app hash on the first such block and halts; start
  new nodes from a snapshot taken after the upgrade.
- Blocks and validator votes are bound to the chain ID (#79, IDOS-7). The
  block hash didn't cover the chain, and a vote signed only the block ID and
  app hash. On two networks with the same validator keys and state, such as a
  copy started from a snapshot of the other, a block and its commit
  certificate from one were valid on the other. Block headers are now version
  1: the chain ID follows the version in the encoding, so it is part of the
  block hash that the leader signs and the votes cover. Votes also sign the
  chain ID ahead of the block ID. Nodes reject blocks of version 0 or of
  another chain, votes signed for another chain, and out-of-sync proofs with a
  header of another chain. Version 0 headers still decode and hash as before,
  so stored blocks keep their hashes and the first version 1 block follows the
  last version 0 one. The block header JSON has `chain_id` from version 1 on.
  In the Go API, `NewBlock`, `SignVote` and `VoteInfo.Verify` take the chain
  ID, and `consensus.Config` needs `ChainID`.

  This changes consensus, with no activation height:
  - All nodes, sentries too, switch at the same height. Stop the leader, wait
    until every other node has its last block, stop them, upgrade all and
    start. A node left behind that height can't sync the remaining version 0
    blocks after the upgrade, and a node that wasn't upgraded can't follow the
    version 1 blocks.
  - A node can't replay blocks from before the upgrade (block sync from
    genesis, for example); new nodes start from a snapshot taken after it.
  - A vote lock written before the upgrade, for a proposal that wasn't
    committed when the nodes stopped, is dropped on start. Otherwise the
    validators that voted for it would refuse every version 1 block at that
    height. The leader's recorded proposal is dropped with it.
- The changeset hash in the app hash tells all row changes apart (IDOS-29).
  Each change from the WAL is encoded to bytes for the hash. Column values were
  concatenated without their lengths (the length was computed and dropped), so
  the rows `("x", "ty")` and `("xt", "y")` gave the same bytes, and two nodes
  whose tables differed like that agreed on the app hash. Relation names had no
  length either, and the message type wasn't encoded: an insert into `tO` could
  encode like a delete from `t`, and truncating `b` and `c` like truncating a
  table named `bds_a.c`. Now each message starts with its pgoutput type
  (`I`/`U`/`D`/`T`), and relation names and column values have a `uint32`
  length prefix (`node/pg/repl.go`).

  This changes the app hash of every block that writes to a hashed table (a
  `ds_*` namespace or the vote store), and there is no activation height: all
  validators must switch at the same height (stop them, upgrade, start). Mixed
  versions disagree on the first block with a write. A node can't replay blocks from before the upgrade (block sync from
  genesis, for example) and halts on the first one with a write; start new
  nodes from a snapshot taken after the upgrade.
- The validator set hash in the block header covers the identifier, key type
  and power of every validator. It looked the validators up by the wrong key,
  so it covered only how many there are, and a node accepted the hash of any
  other set of the same size. A block built on another validator set than the
  node's own is now rejected with `validator set hash mismatch`. Votes and
  commit certificates were already checked against the node's own set. (#92)

  This changes consensus, with no activation height:
  - All nodes, sentries and partner operators' nodes too, switch at the same
    height and in the same window, with the steps of the chain ID entry above
    (#79). Upgraded and older nodes reject each other's blocks with `validator
    set hash mismatch`.
  - A node can't sync or replay blocks from before the upgrade; new nodes
    start from a snapshot taken after it.
  - It must ship in the same release as block version 1 (#79). That release
    drops the vote locks written before the upgrade because their block version
    is older. Released later, a version 1 vote lock for a proposal that wasn't
    committed would stay, and the validators that voted for it would refuse
    every other block at that height, while the leader's recorded proposal
    fails on the old hash.
- Array columns refuse values the engine doesn't support: arrays with more than
  one dimension, or with a lower bound other than 1. Before, a string cast, a
  nested `ARRAY[...]` or a column default could store one. Every later read of
  an array with more than one dimension through the engine failed, and a write
  of either kind while a migration was active could stop the replication
  stream, so the node couldn't commit the block. One-dimensional arrays work as
  before.
  - Every array column created from this version on, by `CREATE TABLE` or
    `ALTER TABLE ... ADD COLUMN`, gets a `CHECK` constraint. A statement that
    would store such an array fails with `violates check constraint
    "<table>_<column>_check"`. The constraint is listed in `info.constraints`.
    Naming a table constraint of your own like that now fails with `already
    exists`; an unnamed one gets a number at the end of its name.
    The owner and any role with the `ALTER` privilege can drop the check with
    `ALTER TABLE ... DROP CONSTRAINT`, and shouldn't: nothing else stops these
    values.
  - An `ARRAY[...]` with an array as an element is refused when the statement
    is planned, with `array dimensionality error`.

  This changes block execution, with no activation height: a transaction that
  stored such an array before now fails, and new tables get a constraint that
  older nodes don't create. Upgrade all validators together, partner operators
  included; mixed versions can disagree on the app hash. A node replaying
  blocks from before the upgrade can too, so start new nodes from a snapshot
  taken after it.

  Array columns created before the upgrade get no check. A row that already
  holds such an array still fails on read if it has more than one dimension,
  and either kind can still stop a migration when the row is written again. To
  find these rows and then add the check, for a table `tbl` in the namespace
  `main` with an array column `col`, run this in PostgreSQL. Add the check on
  every node while all of them are stopped, because it changes which
  transactions succeed:

  ```sql
  SELECT * FROM main.tbl WHERE array_ndims(col) > 1 OR array_lower(col, 1) <> 1;
  ALTER TABLE main.tbl ADD CHECK (array_ndims(col) = 1 AND array_lower(col, 1) = 1);
  ```

### Fixed

- The interpreter's statement cache reuses a prepared statement only while its
  variables have the same types, and a transaction no longer runs a form of a
  statement that a read-only call prepared (#74, IDOS-1). The cache was keyed
  on the namespace and the statement text, but the generated SQL casts each
  variable to its type (`$v` becomes `$1::NUMERIC(6,2)`) and the plan depends
  on those types too. So:
  - Two actions with the same statement text and a variable of different types
    shared the SQL of whichever ran first. With `NUMERIC(6,2)` cached, a
    `NUMERIC(10,4)` value was rounded to two decimals, or failed with a numeric
    overflow.
  - `CREATE OR REPLACE ACTION` with new parameter types kept the old SQL for
    unchanged statements until the next table or index DDL or a restart.
  - A read-only call (RPC `call`) that prepared a statement first also built
    and cached its deterministic form, without default ordering (`ORDER BY`
    every result column). A transaction that ran the statement later used that
    form and read rows in the order Postgres returned them.

  Each entry now keeps the types of its variables and is prepared again when
  they differ. The deterministic and read-only forms are cached apart, and each
  is prepared only by its own kind of execution. Read-only calls get rows
  without default ordering, as they did when they prepared the statement
  first; before, they got it if a transaction had prepared the statement.

  The cache is per node and starts empty, so which SQL a node ran depended on
  its own history (restarts, RPC calls it served), and validators could get
  different app hashes for the same block. This changes block execution (minor
  version bump), only where a node used a stale entry: a node with an empty
  cache already ran what every node runs now. So a node replaying blocks gets
  what the old build gets when it starts empty and serves no RPC calls while
  it syncs. There is no activation height: the old behavior depended on each
  node's cache, not on the chain, so no height could reproduce it. For idOS:
  - No statement ran with variables of other types. Every action version in
    idos-schema since the 0.10 schema (2025-02-25 to `366509a`) was checked.
    The only such statement, in `create_credentials_by_dwg`
    (`$dwg_access_grant_timelock` INT8, then TEXT), changed on 2025-02-28,
    before idOS ran kwil-db 0.10. Of the Go extensions, only the ERC-20 bridge
    passes `NUMERIC` values, always as `NUMERIC(78,0)`.
  - The ordering case applies to statements that both RPC calls and
    transactions run, and changes a result only when it depends on row order.

  Validators don't need to upgrade together. Upgraded ones can't diverge from
  each other this way; older ones still can, as before.
- `string_agg` and `array_agg` no longer depend on the order in which Postgres
  reads rows (#71, IDOS-99, CO48-72). The generated SQL now always orders
  their input by the aggregate's own arguments:
  - `string_agg(x, d)` → `string_agg(x, d ORDER BY x, d)`, and the `DISTINCT`
    form the same way, with both arguments cast to `TEXT`.
  - `array_agg(DISTINCT x)` → `array_agg(DISTINCT x ORDER BY x)`.
    `array_agg(x)` was already ordered.
  - A user `ORDER BY` comes first and the arguments follow as a tie-breaker, so
    `array_agg(x ORDER BY y)` → `array_agg(x ORDER BY y, x)`.

  Before, `string_agg` without `ORDER BY`, and any order-sensitive aggregate
  with an `ORDER BY` that had ties, returned rows in the order Postgres read
  them. That order can differ between validators (other plans, Postgres
  versions or physical row order), so a stored result could differ per node.
  `string_agg(...) OVER (...)` now fails with
  `aggregate ORDER BY is not implemented for window functions`, the same way on
  every node, as `array_agg(...) OVER (...)` already did. Before, it returned
  rows in an order Postgres picked. Literals in a `string_agg` delimiter
  (such as `')'` or `' ORDER BY '`) no longer break a user `ORDER BY`.

  A statement that uses `COLLATE` can't use `string_agg` or `array_agg` any
  more; it fails with `illegal aggregate: "string_agg" cannot be used in a
  statement that uses COLLATE`. Under the `nocase` collation, `'Alice'` and
  `'alice'` are equal, so their order, and with `DISTINCT` which one is kept,
  would still be up to Postgres. Ordering by the arguments can't break that
  tie, and a collation can only come from `COLLATE` in the statement itself.

  This changes block execution (minor version bump), for statements that use
  `string_agg`, or `array_agg` with `DISTINCT`, with an `ORDER BY` that has
  ties or together with `COLLATE`. No idOS action does, and raw statements are
  admitted from the database owner only. While versions are mixed, a block
  that contains such a statement can give a different app hash on upgraded and
  older validators, so roll it out to all validators together. A node
  replaying blocks from before the upgrade can get a different app hash if
  such a statement ran then; start new nodes from a snapshot taken after the
  upgrade.
- Nested action and extension method calls are limited to 64 levels (the
  top-level call counts as one). Past that, the call fails with
  `maximum call depth exceeded` and the transaction fails with
  `CodeUnknownError`. Before, there was no limit, so a recursive action (for
  example `boom() { boom(); }`, or two actions calling each other) overflowed
  the Go stack, a fatal error that `recover()` can't catch, and crashed every
  node that executed it. Calls in a loop don't add up: each call in a loop body
  is one level deeper than the loop. (#63, FAB-18)

  This changes block execution (minor version bump), for transactions with more
  than 64 nested calls only, so blocks without one give the same results on
  both versions. While versions are mixed, a block that contains such a
  transaction gives a different app hash on upgraded and older validators (or
  crashes the older ones, if the recursion doesn't end), so roll it out to all
  validators together.
- P2P: the `/kwil/tx/1.0.0` server stream (`txGetStreamHandler`) now has deadlines:
  `reqRWTimeout` (5s) to read the request and the block sync `tx_get_timeout`
  (default 20s) to write the response. Before, a peer that opened the stream
  and then sent nothing, or never read the reply, held the stream and its
  goroutine until libp2p dropped the connection (CO48-96).
- Validator votes lost on restart are sent again (#62, IDOS-77). A node marked
  an event `broadcasted` as soon as its vote-ID tx entered the in-memory
  mempool, so a restart before the tx landed dropped the vote for good. The node
  now clears the flag for all stored events at startup. The local event store
  changes; block execution and the app hash don't.
- Accounts: `Accounts.Rollback` now clears the account cache (#64, FAB-16).
  `GetAccount` reads through the block transaction, so an account created in a
  block could be cached before the block committed. If the block was then
  discarded (a consensus reset or rollback), the cache kept the account, with
  its nonce and balance, until the node restarted. That node then rejected the
  account's replayed nonce-1 transaction and diverged from the others. After a
  rollback the cache refills from the database. Block execution and the app
  hash don't change.
- `kwild snapshot create` treats rows inside `COPY ... FROM stdin;` blocks of
  the `pg_dump` output as data (#66, CF2-kwil-db-1). Before, it switched to
  parsing validators on any line starting with
  `COPY kwild_voting.voters ... FROM stdin;`, including a user table row, so
  one such row followed by another made the command fail with
  `invalid voter line`. On idOS any EVM key can write one through
  `set_caller_payer`. User rows starting with `--` and empty rows of
  single-column tables were also dropped from the snapshot; they're kept now.
  Block execution and the app hash don't change.
- A broadcast that waits for the commit (`sync` 1, `--sync` in kwil-cli) no
  longer reports a committed transaction as a timeout (#69, IDOS-19). The node
  subscribed to the transaction's result only after putting it in the mempool
  and announcing it, and commit notifies only existing subscribers. If a leader
  committed the transaction in between, the request waited for the full
  broadcast timeout and failed with `CodeTxTimeoutCommit`. The node now
  subscribes first. A second waiting broadcast of the same transaction still
  fails with `transaction already exists`. Commit no longer blocks if a block
  repeats a waited-for transaction (only a faulty leader proposes one): the
  broadcast gets the first result. Block execution and the app hash don't
  change.

- The engine's in-memory state is restored when the database transaction it
  belongs to rolls back (#70, IDOSAPPS-533, IDOS-71, IDOS-84). The engine
  rolled back only the in-memory changes of a call that failed: deployed
  schema, roles and extension caches such as the ERC-20 bridge balances. Where several calls share
  one savepoint, the changes of the calls that succeeded stayed in memory while
  the database dropped them, until the node restarted:
  - An EXECUTE with several argument sets where a later set fails. For example,
    `lock` on a bridge instance with `[[1], [-1]]` left the bridge's in-memory
    balance one unit above `reward_instances.balance` on every node, and a
    withdrawal of the whole bridge balance (`request_balance_withdrawal`)
    then failed (IDOSAPPS-533).
  - A resolution that fails after changing an extension cache (IDOS-71).
  - A block that fails to execute or is rolled back (discarded proposal).
    `TxApp.Rollback` didn't restore the engine, and a failed `ExecuteBlock`
    didn't roll back the TxApp state (accounts, validators) or the pending
    parameter updates at all (IDOS-84).

  The interpreter gets `Snapshot()`, which copies its in-memory state and
  returns a function that restores it. TxApp takes a snapshot before the
  savepoint of each transaction and of each resolution and restores it when
  that savepoint doesn't commit (error, failed commit, panic) or, for a
  transaction, when the enclosing transaction of the spend fails to commit.
  `TxApp.Begin`, now called by `ExecuteBlock`, takes one for the block, which
  `TxApp.Rollback` restores and `TxApp.Commit` drops. A failed `ExecuteBlock`
  now rolls back the TxApp state and the chain context the same way as
  `BlockProcessor.Rollback`. Each transaction makes one more copy of the
  engine state; each call already made one.

  This changes block execution (minor version bump), only after such a failed
  transaction, resolution or block: the in-memory state now matches the
  database, where before it could be ahead of it. Roll it out to all
  validators together (stop them all, upgrade, start). While versions are
  mixed, any user can make the older validators drift again with a failing
  EXECUTE like the one above, and a later transaction that reads the bridge's
  in-memory balance (`issue`, `unlock`, `request_balance_withdrawal`) can then
  succeed on older validators and fail on upgraded ones, which gives a
  different app hash. A node replaying blocks from before the upgrade can get
  a different app hash if such a failure was followed by a transaction that
  read the drifted state; start new nodes from a snapshot taken after the
  upgrade.
- User RPC methods answer requests the node can't serve with a client error
  instead of `-32603`, the only code the server sends as HTTP 500, and log the
  cause of real failures (#80):
  - `user.get_withdrawal_proof` failed for every request with a valid epoch ID
    and recipient, with `user does not have privilege SELECT on namespace
    "kwil_erc20_meta"`, on a network that revokes `SELECT` on
    `kwil_erc20_meta` from the `default` role to close ad-hoc reads through
    `user.query` (idOS does). Its fixed reads of the bridge tables now run on
    a read-only transaction with authorization overridden, as the extensions'
    own reads do; `user.query` stays closed. An unknown epoch is `-32602`
    again. The same reads in `user.listener_sync_status` failed silently, so
    `escrow_address` and `erc20_address` were empty; a failure there is now
    logged as a warning. Messages for real failures no longer include the
    engine's error text.
  - `user.changeset_metadata`, `user.changeset` and
    `user.migration_genesis_chunk` returned `-32603`, with no log line, for
    every request while no migration is active, and during a migration for a
    height outside it, a height not recorded yet, a genesis snapshot not
    created yet or an index out of range. These are now `-32602` with the
    reason (`no active migration`, `migration data unavailable: ...`); the
    migrator returns `ErrDataUnavailable` for them. Read failures stay
    `-32603` and are logged with the height or chunk index.
  - `user.authenticated_query` with an unknown `auth_type`, or a sender the
    authenticator can't read, returned `-32603`. It now returns `-601`
    (`ErrorIdentInvalid`), as `user.call` does.

  Block execution and the app hash don't change. `task test:unit` now also
  runs the user service tests that read `kwil_test_db` through the erc20 test
  shims (`kwiltest` tag); CI didn't run them before.
- The ERC-20 bridge derives the ID of a reward instance from the escrow address
  in its EIP-55 checksum form (#83, CO48-31). The ID hashed the `escrow` string
  as given, while `reward_instances` is unique on the 20-byte address. A `USE
  erc20` for an existing escrow spelled in another case (lowercase, for
  example) got a new ID, missed the existing instance, registered two
  ordered-sync topics and then failed on the unique constraint. The
  transaction rolled back the topic rows but not the in-memory topic cache,
  which kept them until the node restarted. Now every spelling of one address
  maps to one ID and takes the existing-instance path. Strings that aren't
  addresses are hashed as before, and `USE` rejects them.
- A `USE erc20` of an inactive instance that hasn't synced yet activates it, as
  it already did for a synced one (#83). It started the state poller but left
  the instance inactive in the database and in memory, and dropped the new
  `distribution_period`. Once the instance synced, the deposit listener didn't
  start, bridge calls were refused until another `USE`, and a later `UNUSE`
  left the poller running.

  Both entries change block execution for such `USE` statements only, with no
  activation height: upgrade all validators at the same time. IDs of instances
  created with a checksummed escrow don't change; an instance created with
  another spelling would get a new ID, and its alias would point at a missing
  row. On idOS networks every escrow comes from `idos-schema`'s
  `schema_addons_*.sql` files, all checksummed, and none was disabled and used
  again, so replaying blocks from before the upgrade gives the same app hash.
- The changesets of a network migration keep the text `NULL` and empty arrays.
  Before, a text column holding the word `NULL` was replayed as an empty
  string, the text `"NULL"` lost its quotes, and the string `NULL` in a
  `text[]` became a NULL element. An empty `text[]` was replayed as an array
  with one empty string, and an empty array of any other type stopped the
  replication stream, so the node couldn't commit the block. A `text[]` with
  more than one dimension was replayed with garbled elements. Now writing one
  while a migration is active stops the replication stream, so the node can't
  commit the block.

  This matters only for changesets written while a migration is active. Block
  execution, the app hash and the changeset format don't change, so validators
  don't have to upgrade together. Don't mix versions while a migration collects
  changesets: nodes would write different changesets for such rows.
- Replaying the changesets of a network migration keeps arrays with a NULL
  element and small `numeric` values:
  - A changeset with a `numeric[]` or `uuid[]` value that holds a NULL element
    crashed the node that replayed it, and with it every other node of the new
    network, in the same block. Now the value is replayed.
  - A `numeric` value below 0.000001, in a column or as an array element, was
    written into the changeset in scientific notation and replayed as 0. Now
    the changeset carries PostgreSQL's own text and the value is replayed as
    it is.

  Array arguments of a query change too. `types.DecimalArray` writes a nil
  element as NULL instead of panicking. An empty `types.DecimalArray`, and an
  empty `uuid[]` or `numeric[]` in the inferred query mode
  (`QueryModeInferredArgTypes`), are written as an empty array, not as SQL
  NULL. Nothing in the node passes them, so block execution doesn't change. An
  extension that passes one stored NULL before and stores `{}` now.

  This matters only for a network migration. Block execution and the app hash
  don't change, so validators don't have to upgrade together. All nodes of a
  new network need this version before a migration starts. Don't mix versions
  while a migration collects changesets: old and new nodes would write
  different bytes for a `numeric` value.

- The migration listener of a new network sends every byte of a changeset once
  and deletes every chunk it stored. With the default block size, a changeset
  over 1,000,000 bytes was sent cut short or with bytes repeated, and stored
  chunks were left behind. A node restarted in the middle of a height crashed
  on the chunks it already had; now it finishes the height.
  - Metadata from the old network whose chunk count doesn't match its sizes, or
    a stored chunk that is missing, stops the listener with an error.
  - The listener logs the size of each changeset event, not its data.

  Only migration mode changes. Block execution and the app hash don't, so
  validators can upgrade one at a time. Every validator of a new network must
  run this version before a migration starts: older and newer nodes send
  different events for the same changeset, and neither set may reach two
  thirds of the votes. A migration that already passed such a changeset on an
  older version has to be started again.

### Security

- `kwil-cli utils generate-key --out` creates the key file with mode 0600 and
  refuses a path that already exists, also a symlink. Before, the file had mode
  0644, readable by every user of the host, and an existing file was replaced
  and kept its mode. Key files written by older versions keep their mode: run
  `chmod 600 <key-file>` on them. A script that wrote to the same path twice
  must remove the file first. Only kwil-cli changes; nodes, block execution and
  the app hash don't.
- `kwil-cli configure` and the gateway sign-in create `config.json` (private key)
  and `auth.json` (session cookies) with mode 0600, and a new config folder with
  0700. Before, they were 0644 and 0755, readable by every user of the host. An
  existing `config.json` is set to 0600 the next time `kwil-cli configure` runs,
  and an existing `auth.json` the next time kwil-cli opens it, also only to read
  it; until then, run `chmod 600 ~/.kwil-cli/config.json ~/.kwil-cli/auth.json`.
  An existing folder keeps its mode: run `chmod 700 ~/.kwil-cli`. A file that
  kwil-cli can't make private, for example because it belongs to another user,
  is now refused with an error. Only kwil-cli changes; nodes, block execution
  and the app hash don't.
- Peer exchange (PEX) limits what a peer can put in the local peerstore. Before,
  one response of under 1 MB added thousands of attacker-chosen peers.
  (CO48-97, #65)
  - A PEX response carries at most 200 peers. A node sends a random 200 of its
    connected peers, and a receiver ignores the rest.
  - At most 8 addresses are kept for a discovered peer, and the node dials a
    discovered peer only at the addresses it kept.
  - Once 1000 peers that the node admitted have addresses (see CO48-97b
    below), new discovered peers are skipped, unless they were added
    explicitly (persistent, whitelisted, validator or bootnode peers).
  - Discovered peers go through the connection gater again: in private mode
    only whitelisted peers are stored, and blacklisted peers never are.
- The libp2p connection manager is on. With `low = max(60, 2 ×
  target_connections)`, it trims connections above `low + 40` down to `low`.
  It drops crawlers and peers without the required protocols first, and never
  persistent whitelisted peers. New connections have a one-minute grace period.
  A disconnected peer is reconnected right away only while the node is below
  `target_connections` or if the peer was added explicitly; otherwise the
  regular peer maintenance reconnects when needed. (CO48-97, #65)

  P2P only: block execution and the app hash don't change.
- The DHT no longer fills the peerstore past these limits. A connected peer
  could answer a DHT lookup with tens of thousands of peers at any addresses
  (up to 4 MB per answer). The node stored them, wrote them to
  `addrbook.json` every 20 seconds, loaded them again for about two days after
  a restart, dialed them while below `target_connections`, and counted them
  against the 1000-peer limit, so PEX stopped adding real peers.
  (CO48-97b, #81)
  - Peer management saves, dials and counts only the peers it admitted: from
    PEX, the address book, validators, bootnodes and persistent peers, and
    peers that connected and are on this chain. Other peerstore entries (DHT
    answers, snapshot providers) don't count.
  - DHT lookups query only those peers and connected ones. The DHT keeps at
    most 8 addresses for a peer from a lookup answer or provider record, and
    they expire on their own. State sync uses at most 100 snapshot providers
    per discovery round (the libp2p default, now set explicitly) and keeps at
    most 8 addresses for each.
  - The address book keeps at most 8 addresses per peer, and loading it adds
    at most 1000 discovered peers. Persistent, whitelisted and blacklisted
    entries are always loaded.
- The connection manager no longer trims connections to validators and
  bootnodes; they are protected like persistent peers. (CO48-97b, #81)

  P2P only: block execution and the app hash don't change.
- Block sync by height checks the block a peer sends before using it: the
  block must be at the requested height, hash to the block hash in the
  response, and its transactions must match the header (count and merkle root).
  If not, the node logs it and asks the next peer. Before, the node took the
  first response it could decode, and the commit info signatures were checked
  only against the hash the peer claimed. A peer could send a real hash and
  commit info with another body, and a syncing or catching-up node executed it,
  got an app hash mismatch and halted, or failed the sync on a bad merkle root.
  Block announcements and statesync already checked this. Block execution and
  the app hash don't change. (#67, CF2-kwil-db-4)
- A node checks the votes of a commit info from a peer before it halts or
  rolls back on it, and a block or commit info that doesn't verify no longer
  stops a syncing node. (#82, CF2-kwil-db-4b)
  - Block announcements: a validator that had executed the proposal compared
    the announced app hash and param updates with its own before it checked
    the votes, and halted on a mismatch. Any peer that knew the proposal's
    block ID (proposals go to all peers) could halt it with a made-up app hash
    and no votes. An announcement of another block made it roll back the block
    it had executed, also before the votes were checked. Now the votes are
    checked first, and an announcement that fails is logged and ignored.
  - Validator catch-up checked the votes of the fetched commit info only after
    it had compared the app hash (and halted) or rolled back. It now checks
    them first.
  - Block sync, catch-up and the startup sync stopped the node on any block or
    commit info from a peer that failed verification. They now log `Invalid
    block from the network, fetching it again` and fetch the block again, from
    peers sampled anew, up to 30 times with backoff (up to 30 s), then stop as
    before.
  - Param and validator updates in a commit info aren't signed. A node halted
    when the param updates differed from its own, even with a matching app
    hash, which covers them. Now it halts only on an app hash mismatch, logs
    other param updates, and stores its own param and validator updates with
    the block. The halt reason for an app hash mismatch reads `AppHash
    mismatch, halting the node. expected: <computed>, received: <commit info>`
    on every path.
  - The validator updates of a block were never filled in, so the
    `validator_updates` of a commit info (block RPC `commit_info`, block
    announcements) were always empty. Blocks that change the validator set now
    list the changes there. Nothing reads them to change the validator set.

  Block execution and the app hash don't change: validators can upgrade one at
  a time.
- A validator signs an Ack for at most one block per height. Before, when the
  leader sent a different block for the same height with a later timestamp,
  the validator dropped the block it had voted for and voted again, so a
  leader that equivocates could collect Acks for two blocks and commit
  different blocks at one height on different nodes. (#72, IDOS-125)
  - Before it sends an Ack, the validator writes the height, parent and block
    hash to `<root>/vote-lock.json` and syncs it, so a restart doesn't forget
    the vote. It then refuses other blocks at that height, logs each one once
    (`Refusing block proposal: already voted for a different block at this
    height`) and doesn't download them. It still commits any block at that
    height that comes with a valid commit certificate. If the file can't be
    written, it sends no Ack and rolls the block back, and executes it again
    when the leader rebroadcasts it.
  - The vote stops binding once the height is committed, or when the node
    applies `kwild validators replace-leader` at that height and the vote was
    for the replaced leader's block. That release lasts until a restart: on
    disk the vote stays until the node votes again, so if the node restarts
    before the height is committed and doesn't apply the replacement again
    (a rollback or a later `replace-leader` removes the pending one), the vote
    binds again. A Reset from the leader doesn't release it. A validator votes
    only for blocks signed by the leader it currently follows, so a proposal
    from the replaced leader that is still queued gets no vote, and the new
    leader's block replaces the replaced leader's block whatever their
    timestamps.
  - The leader writes its proposal, with the block, to the same file before it
    broadcasts it. After a restart it proposes that block again, not a new
    one that the validators which voted would refuse. After a
    `kwild block reset` the leader proposes a new block, as before.
  - A validator that hasn't voted yet (still executing) still switches to a
    later proposal. If validators already voted when the leader's operator
    runs `kwild block reset`, they refuse the new block, and the network stays
    at that height when not enough validators are left to reach a majority. To
    release a vote, stop the node and delete `vote-lock.json`; only do that if
    the block it voted for can't be committed, since releasing votes is what
    lets a leader commit two blocks. `kwild setup reset --all` deletes it.
  - This protects against a lone equivocating leader when the number of
    validators is even (two majorities share at least two validators, so
    another one would have to vote twice). With an odd number, two majorities
    can share only the leader.

  Block execution and the app hash don't change. Upgrade the leader first:
  an older leader that restarts in the middle of a round proposes a new
  block, which upgraded validators that voted would refuse.
- The total power of the validator set can't overflow any more (#76, IDOS-55).
  Upstream relied on CometBFT's limit of `MaxInt64 / 8` and had none of its own
  after it dropped CometBFT. A join request could ask for any power up to
  `MaxUint64`, and the validator powers were summed unchecked. Once approved
  joins took the total above `MaxInt64`, it wrapped to a negative number, so did
  the 2/3 threshold, and a single vote confirmed any resolution (validator
  joins and removals, bridge events). The ERC-20 bridge's epoch threshold
  (`totalPower*2`) wrapped once the total was above `MaxInt64 / 2`.
  - A validator join that asks for more than `voting.MaxTotalPower`
    (`MaxInt64 / 8`) fails with `CodeInvalidAmount`.
  - `SetValidatorPower` refuses a power that would take the total of the set,
    with the updates already made in the block, above `MaxTotalPower`. An
    approved join that would is logged (`error resolving resolution`) and not
    applied, and a genesis file with more fails when the chain is initialized.
    Lowering a power is always allowed.
  - If the total still doesn't fit in an int64 (a set built before this fix),
    block execution fails instead of confirming resolutions, and the bridge's
    `vote_epoch` fails instead of confirming the epoch. The bridge threshold is
    now `total - total/3`, the same value as before wherever the old formula
    didn't overflow.

  This changes block execution (minor version bump), only for join requests
  above the limit, approvals that would take the total above it, and bridge
  `vote_epoch` calls with a total above `MaxInt64 / 2`. `kwild validators join`
  always asks for power 1, so blocks without such a request give the same
  results on both versions. There is no activation height, as with #60, #63
  and #71. While versions are mixed, a block with a join request above the
  limit gives a different app hash on upgraded and older validators, so roll it
  out to all validators together. A node replaying blocks from before the
  upgrade gets a different app hash if such a request ran then; start new
  nodes from a snapshot taken after the upgrade.
- A foreign key to a table in another namespace needs `SELECT` and `ALTER` on
  that namespace (#77, IDOS-41). `CREATE TABLE` and `ALTER TABLE ... ADD FOREIGN
  KEY` checked only `CREATE` or `ALTER` on the namespace of the statement, so
  a role with that could reference any table, for example `main.users`,
  without any privilege on it, and then:
  - see whether a key exists in the referenced table, by inserting it into its
    own table, which revoking `SELECT` was meant to prevent;
  - keep the referenced rows from being deleted or getting a new key (with
    the default `NO ACTION`), and the table from being dropped without
    `CASCADE`, in a namespace it can't write to.

  Postgres has a `REFERENCES` privilege for this. Kwil has none, and adding one
  changes the `kwild_engine.privilege_type` enum, so a reference needs what
  reading and changing the referenced namespace need. That namespace must also
  be one that can be changed, for the owner too: a reference to `info`, to an
  extension namespace (unless the extension itself creates it) or to a Postgres
  schema that isn't a namespace (such as `kwild_engine`) fails, the way
  `ALTER` on it does. A reference within the statement namespace still needs
  only `CREATE` or `ALTER` on it, and `CREATE TABLE IF NOT EXISTS` on a table
  that exists is still a no-op.

  This changes block execution (minor version bump), only for such DDL. On
  idOS none could run: raw statements are admitted from the database owner
  only (#38), actions can't hold DDL, no role but the owner has `CREATE` or
  `ALTER`, and idos-schema declares no foreign key to another namespace. There
  is no activation height. Roll it out to all validators together. A node
  replaying blocks from before the upgrade gets a different app hash if such a
  statement ran then; start new nodes from a snapshot taken after the upgrade.
- Replaying the changesets of a network migration rejects malformed changesets
  with an error. Before, they could crash the node or make it allocate
  gigabytes of memory.
  - A changeset entry, relation or tuple whose counts or lengths go past its
    data is rejected before memory is allocated for it.
  - A relation column without a type is rejected, and so is an entry whose
    column count differs from its relation's. Both crashed the node.
  - Deletes in a changeset decode. Before, every delete stopped the replay.

  Invalid input still stops block processing, now with an error. On a network
  that replays no migration, block execution, the app hash and the changeset
  format don't change, so validators don't have to upgrade together. On a
  network that replays a migration, all validators must run this version before
  it starts, because the old version stops at the first delete.
- Migration replay quotes the schema, table and column names in the statements
  it builds from a changeset, and refuses relation metadata with a name that is
  empty, longer than 63 bytes, not valid UTF-8 or contains a NUL byte. Before, a
  name with capitals, a quote or a reserved word changed what the statement did
  or made it fail.

  This matters only on a chain that applies the changesets of a network
  migration. For the lowercase names the engine creates, replay writes the same
  rows, so block execution and the app hash don't change and there is no
  activation height. Upgrade all validators of the receiving chain before a
  migration starts.
- A network migration checks which relation a changeset entry refers to. Before,
  an entry that referred to a relation the changeset didn't declare crashed
  every node with a panic when the block applied it. Now the block fails with
  `invalid relation index <index> for <count> relations at height <height>`,
  and nothing of that changeset is written. Validators log the error and stay
  up; the leader stops with the error. No block is produced until the migration
  data is repaired.

  This matters only on a network whose genesis sets migration heights. Block
  execution of valid changesets, the app hash and the changeset format don't
  change, so validators don't have to upgrade together.
- A network migration checks the number of account spends in a changeset. A
  changeset whose block spends claim more entries than its data holds is refused
  before memory is allocated for them. Before, a few bytes could make every node
  that replays the migration ask for up to 32 GiB. Now the block that applies it
  fails with `invalid block spends count`, and nothing of that changeset is
  written. The bad changeset isn't skipped: no block is produced until the
  migration data is repaired.

  This matters only on a network that replays a migration. Block execution of
  valid changesets, the app hash and the changeset format don't change, so
  validators don't have to upgrade together.
- A network migration applies a changeset only when it is complete. Before, a
  changeset with a missing chunk, or with 1 to 4 leftover bytes at its end, was
  applied as if it were complete and its chunks were deleted, so the new network
  lacked rows without an error.
  - An approved chunk is refused when its index isn't below its number of
    chunks, when that number is above 2147483647, or when it differs from the
    number stored for the height. Before, such a chunk could be counted in place
    of a missing one. A refused chunk is logged and dropped, and the block goes
    on; the migration waits at that height until all its chunks are there.
  - A changeset with a missing chunk or leftover bytes fails the block, and
    nothing of it is written. Validators log the error and stay up; the leader
    stops with the error. No block is produced until the migration data is
    repaired.
  - A migration whose last block has no changes can finish. Before, that block
    failed.

  This matters only on a network whose genesis sets migration heights. Block
  execution of valid changesets, the app hash and the changeset format don't
  change, and there is no activation height. All validators of the receiving
  network must run this version before a migration starts, because older and
  upgraded nodes would store different chunks.
- Migration replay refuses a changeset that names a schema other than a
  namespace of the receiving chain: the node's own schemas, those of PostgreSQL
  and `info`. The block fails with `changeset at height <height> names schema
  "<schema>", which is not a namespace a migration copies`, and nothing of the
  changeset is written. Before, such a changeset was written with the node's
  superuser role.

  This matters only on a chain that applies the changesets of a network
  migration. Valid changesets replay the same rows, so block execution and the
  app hash don't change and there is no activation height. All validators of the
  receiving chain must run this version before a migration starts: an old node
  would apply such a changeset and a new one refuses it.
- The admin commands no longer send the admin password over plain HTTP to a
  remote host. An address without a scheme means `http://`, so
  `-s <host>:8584 --pass ...` sent it in clear. Such a command now fails before
  it connects.
  - With a password, use an `https://` address, a UNIX socket or a loopback IP
    such as `127.0.0.1`. `localhost` is refused, because a name can resolve to
    another host. A password written into the address counts too, and any `@`
    in the address counts as one. Percent-encode special characters in it.
  - TLS files (`--authrpc-cert`, `--tlskey`, `--tlscert`) need an `https://`
    address. Before, they were ignored without one.
  - Redirects are not followed.

  Client only: the node, block execution and the app hash don't change, so
  validators don't have to upgrade together.
- A network migration refuses an approved chunk for a height it can't replay.
  Before, a chunk was stored for any height. One for a height that was already
  applied, outside the migration's start and end height, or of 2^63 or more
  could stop the replay for good without an error, and a second changeset for
  the start height was applied on top of later blocks.
  - A chunk is refused when the genesis sets no migration heights, when its
    height is outside them, and when its height isn't above the last one
    applied.
  - It is also refused when the height it names as the previous one with changes
    isn't below its own, or is below the last one applied. Such a chunk could
    stop the replay too.
  - A refused chunk is logged as a warning (`error resolving resolution`) and
    dropped, and the block goes on.
  - The checks cover only the heights. An approved chunk that passes them but is
    wrong can still stop the replay, for example one that names a wrong previous
    height between the last one applied and its own, a wrong number of chunks, or
    a height that had no changes. One for the end height can end the migration
    before the heights in between are applied.

  This matters only on a network whose genesis sets migration heights. On any
  other network the app hash doesn't change, and block execution changes only if
  a chunk is approved, which honest nodes never send there, so validators don't
  have to upgrade together. On a network that replays a migration, all validators
  must run this version before it starts, because an older node stores a chunk
  that a newer one refuses.

## 0.12.4 - 2026-11-27

Block execution and the app hash don't change, so validators can upgrade one at
a time.

### Fixed

- Traces: the node's tracer provider is no longer the global OpenTelemetry one.
  With it global, libp2p's DHT (which traces through `otel.Tracer`) sent its
  periodic peer lookups as traces, with peer IDs and addresses, about four
  times as many spans as the requests. Only the spans of `node/metrics`
  (`metrics.Tracer`, set by `metrics.SetTracerProvider`) are recorded now.

## 0.12.3 - 2026-11-27

Request traces. Block execution and the app hash don't change, so validators
can upgrade one at a time.

### Added

- Traces (#54), exported with the metrics (`[telemetry] enable = true`) over
  OTLP. Spans are recorded only under a request, so block execution and
  background jobs record nothing:
  - JSON-RPC server span per request to a registered method on the user RPC
    server (not the admin server). It continues the caller's W3C `traceparent`;
    the error code is recorded, the message isn't. A panicking handler ends
    the span as `-32603`.
  - `action <namespace>.<action>` span per top-level action call, with
    `kwil.call.kind`, `kwil.namespace`, `kwil.action` and `kwil.result`.
  - `pg <COMMAND>` span per SQL statement (pgx query tracer), with the command,
    returned rows and SQLSTATE on failure. No SQL text, arguments or error
    messages.
- The tracer provider samples by the parent (`ParentBased(AlwaysSample)`) and
  uses the W3C trace-context propagator.
- CORS on the RPC server allows the `Traceparent` and `Tracestate` headers.

## 0.12.2 - 2026-11-26

Logging and telemetry. Block execution and the app hash don't change, so
validators can upgrade one at a time.

### Added

- Metrics (`[telemetry] enable = true`; `node/metrics/instruments.go`).
  Recording them doesn't change block execution or the app hash. OpenTelemetry
  instrument names:
  - `action.calls{kind, namespace, action, result}` and
    `action.duration{kind, namespace, action}` (ms): top-level action calls.
    `kind` is `tx` (in a transaction, every node executes it), `call`
    (read-only, `user.call`) or `internal` (an extension without a transaction
    context). Only actions that exist are recorded, so action names a client
    makes up don't become series; calls of those fail before the lookup and
    show in the RPC metrics. After 1000 distinct namespace/action pairs,
    further ones are recorded as `other`, since a series stays for the life of
    the process even after its action is dropped. A transaction with several argument sets counts
    one call per set. The duration histogram has fewer buckets (5 ms to 10 s)
    than the other latency histograms, since it has one per action.
  - `tx.executed{type, result}`: transactions executed in blocks, by payload
    type, including ones that fail with a recovered panic.
  - `mempool.txs`, `mempool.bytes`: mempool size.
  - Go runtime of the process from `runtime/metrics`: `go.goroutines`,
    `go.memory.heap_objects_bytes`, `go.memory.mapped_bytes`,
    `go.gc.heap_goal_bytes`, `go.gc.cycles`.
  - ERC-20 bridge, per active instance (`bridge` ID, `chain`), as of the end
    of the last block; a disabled or removed instance is no longer reported: `erc20.epoch.age_seconds` (block time since the current epoch
    started) and `erc20.epoch.finalization_waiting{reason}`, 1 while an epoch
    that is due can't be finalized because it has no rewards (`no_rewards`) or
    the previous epoch isn't confirmed (`previous_unconfirmed`). (#52)

### Changed

- Log levels. A node logged about 58 000 lines a day at `info`, nearly all of
  them repeated on every block, and warnings for normal states. Logging only;
  block execution and the app hash don't change.
  - Consensus logs `Committed Block` at `info` on every node. The leader also
    logs `Starting a new consensus round` and the majority line with the ack and
    nack counts. Block proposals, agreeing votes, acks and `Executed block` are
    `debug`. A nack vote is now a warning (was `info`), like a vote with an
    apphash mismatch.
  - The state component hashes (`AppState updates`, a separate `info` line on
    every block) are now part of `Committed Block`. A node that halts on an
    apphash mismatch (follower on commit or catch-up, leader on too many nacks)
    logs its own as an error first, so the two can be compared for the same
    height.
  - ERC-20 bridge `end_block`: the per-block trace (`[ENDBLOCK]`, `[MERKLE]`,
    `[REWARDS]`) is `debug`. "No rewards in epoch yet, delaying finalization"
    and "Previous epoch not confirmed yet" were logged every block, the first
    as two warnings; each is now one `info` line when the state starts, then
    `debug`. Finalizing an epoch stays `info`.
  - Peer discovery no longer dials the node itself. Discovery returned the
    node's own address every round, which logged "dial to self attempted" as a
    warning about every two minutes. Re-adding known peer addresses is `debug`.
  - Postgres errors caused by the transaction or call (classes 22 and 23,
    `ERROR()` in an action) are `debug` instead of a warning on every node; the
    error reaches the caller and `failed transaction` already logs it. The old
    check only recognised pre-0.10 `ds_` namespaces.
  - Snapshots: creating and serving chunks logs per chunk at `debug`. The
    snapshot's own lines (`pg_dump successful`, `Chunk files created`, catalog
    and metadata sent to a peer) stay `info`.
  - A rejected `user.broadcast` logs `failed to broadcast tx` at `info` (was
    `error`); the client gets the error. A response the client hung up on is
    `debug`, one cut off by the RPC timeout a warning. (#51)

## 0.12.1 - 2026-11-25

Telemetry only (`[telemetry] enable = true`, off by default). Block execution
and the app hash don't change, so validators can upgrade one at a time.

### Fixed

- Metrics no longer grow with every block. The instruments recorded the block
  height, block and payload sizes, latency, transaction count and error text as
  attributes, and the SDK kept each new attribute set for the life of the
  process and exported all of them on every interval. A view now keeps only
  attributes with a fixed set of values (`method`, `status`, `type`, `proto`,
  `operation`, `reason`, `permanent`, `direction`) and drops the rest before
  aggregation. `query.latency` and `query.errors` record the SQL command
  (`INSERT`) instead of the full command tag with its row count (`INSERT 0 5`),
  and `query.errors` no longer carries the error text. Blacklist metrics record
  a reason other than `manual` or `connection_exhaustion` (free text from the
  admin service) as `custom`; the blacklist and the logs keep the full reason. (#49)
- Latency histograms (milliseconds) use bounds from 0.5 ms to 30 s instead of
  the SDK default, which starts at 5 ms. (#49)

### Added

- The telemetry resource reads `OTEL_SERVICE_NAME` and
  `OTEL_RESOURCE_ATTRIBUTES`. (#49)

## 0.12.0 - 2026-11-17

Block execution changes for transactions with an invalid signature only.
Blocks without such a transaction give the same results on both versions, so
validators can upgrade one at a time. While versions are mixed, a block that
contains a transaction with an invalid signature gives a different app hash on
upgraded and older validators, and upgraded validators can halt. Keep the
mixed-version window short. A node replaying blocks from before the upgrade can
fail a transaction that was executed then; start new nodes from a snapshot
taken after the upgrade.

### Changed

- Block execution verifies the signature of every transaction in a block, not
  only context-bound ones, instead of relying on the mempool check of the node
  that admitted it. A transaction whose signature doesn't verify fails with
  `CodeInvalidSignature` and isn't executed; the rest of the block still runs. A
  block transaction without a body fails the same way. (#46)

### Fixed

- Block validation rejects a block that contains a transaction without a body
  with an error, before reading any transaction field. Before, `validateBlock`
  dereferenced the missing body. After such a rejection the node still accepts
  the next block announced or synced for that height. (#47)

## 0.11.1 - 2026-11-12

Mempool only. Block execution and the app hash don't change, so validators can
upgrade one at a time.

### Security

- The mempool rejects a `transfer` without an amount (`ErrInvalidAmount`).
  Before, such a transaction could panic the node during mempool recheck.
  (IDOS-124, #44)
- A panic while rechecking a mempool transaction evicts that transaction and is
  logged instead of crashing the node. (#44)
- The recheck at the end of block sync holds the mempool lock, like the other
  recheck callers, so no unchecked transaction is queued while it runs. (#44)

## 0.11.0 - 2026-11-03

Validators must upgrade together. Several of these changes affect how proposals
are voted on and how blocks are executed.

### Breaking

- `user.authenticated_query` is limited to the database owner. Other signers get
  the new error `ErrorAuthenticatedQueryOwnerOnly` (`-1009`). `kwil-cli` falls
  back to `user.query` when it gets this error. (#42)
- The mempool rejects transactions that can never do anything useful. Unless the
  sender is the database owner, it rejects `raw_statement`, `execute` on an action
  that is missing, `VIEW`, `PRIVATE`, `SYSTEM` or `OWNER`, and validator or
  resolution payloads from senders without validator power. Rejections wrap
  `types.ErrTxNotAdmitted` (`CodeInvalidTxType`). (#38)
- Consensus transactions must use the authenticator type exactly as registered,
  so `MM_TOKEN` or `ED25519` is rejected. (#32)
- `PrepareProposal` takes a `blockTime` argument. If a context-bound auth check
  such as `mm_token` expiry fails, that transaction fails with
  `CodeInvalidSignature` and the rest of the block still runs. Before, the whole
  block aborted. The leader filters these transactions out at proposal time, and
  recheck re-verifies them. (#41)
- Followers skip proposals timestamped more than 1 minute ahead of local time.
  They NACK proposals whose timestamp isn't after the previous block's. The leader
  steps its timestamp to at least 1 ms after the previous block. Validators need
  NTP. (#34)
- Upgrade v3 of the vote store drops the retired `xrpl_access_grant` resolution
  type, and upgrade v2 of the event store deletes leftover events of that type.
  (#28)

### Security

- Consensus:
  - Each commit signer counts once toward quorum. (#16)
  - Resolutions that have already expired are no longer confirmed by votes in the
    expiry block. (#29)
  - Unverified Gnosis-style `vote_epoch` signatures no longer block epoch
    confirmation. (#12)
  - Out-of-sync NACKs that don't prove the leader is behind are ignored. (#26)
  - Block-proposal reads are bounded, so a stalled peer can't hold the proposal
    slot. (#23)
  - A large block hashes the same on every node because pgoutput streaming is
    disabled in the replication monitor. This ports part of upstream #1748.
    (MYT-06, #40)
- Mempool and transactions:
  - Transactions without a body or signature are rejected before they reach the
    mempool, and a panic during admission no longer leaves the transaction
    queued. (#14, #19)
  - Empty encoded values return an error instead of panicking. The payload
    encoding is validated at admission and during execution. (#18)
- Engine and parser:
  - `CREATE OR REPLACE ACTION` on an existing action requires `DROP`. (#13)
  - Namespace denials stay in force after a global `GRANT`. (#15)
  - SELECT privileges are checked on table-function arguments and on the sources
    of `INSERT`, `UPDATE` and `DELETE`. (#31)
  - Array index assignment is capped at 1,048,576 to prevent OOM. (#22)
  - Parse tree depth is limited to prevent fatal stack overflows. (MYT-14, #39)
- Decoders and P2P:
  - Ordered-sync and evm-sync decoders reject length prefixes larger than the
    remaining buffer. An EVM event that can't be decoded is skipped instead of
    halting the chain. (#24)
  - `ConsensusReset` messages whose TxID count exceeds the payload are
    rejected. (#27)
- State sync and restore:
  - Chunk downloads are capped at the protocol chunk size. (#25)
  - Snapshot chunk metadata is validated before use. (#35)
  - The anchor block is verified against trusted providers. (#36)
  - A restore that wasn't accepted (killed, or not verified) is wiped on
    restart. (#33)
  - Genesis and migration restores run `psql` in restricted mode. (#30)

### Fixed

- Changeset replay skips no-op updates and unchanged TOAST columns. (#17)

### Internal

- `task test:unit` runs packages that don't use Postgres in parallel. (#21)

## 0.10.4 - 2026-09-25

### Security

- Ad-hoc SELECTs require SELECT on every namespace they read, not just the
  statement namespace. (#6)
- Negative or missing transaction fees are rejected, so fees can't mint
  balance. (#9)
- State-sync snapshots are restored through restricted `psql` after their hash
  is checked, and a failed restore is rolled back. (#10, #11)

### Changed

- PostgreSQL 16.15, and improvements to the Docker setup.

## 0.10.3 - 2026-09-08

### Added

- `mm_token` authentication for idOS wallet authorization. Token expiry is
  enforced over RPC, in the mempool and during block execution. (#7)

### Security

- `user.authenticated_query` always checks the challenge and signature. First it
  was rejected unless RPC private mode was on (#4), then it was allowed in open
  mode with mandatory authentication (#5).

## 0.10.2 - 2026-03-18

### Added

- Arbitrum and Hardhat chains for the ERC-20 bridge. (#2)
- ERC-20 bridge and oracle can sign withdrawals with a custodial Gnosis Safe or
  with the validator key, and Gnosis Safe-style signatures are verified. (#1)
- Listener sync status on the user RPC, for EVM listener health checks. (#3)

### Changed

- The resolution expiry period went from 1 hour to about 1 month. There are more
  initialization retries, and nonce sync recovers from invalid-nonce errors. (#1)
