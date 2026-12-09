# Checkpoint: SQLite DSN gets a busy timeout (withdrawn)

Branch `fix/sqlite-busy-timeout` (`7363582`, `a8035f4`) was not merged. The review
(`docs/reviews/2026-12-09-sqlite-busy-timeout.md`, CHANGES) showed the diagnosis was
wrong: `glebarez/go-sqlite` runs `pragma BUSY_TIMEOUT(5000)` on every connection, so
production already waited 5 s, and the patch's case-sensitive guard would have
overridden an explicit `BUSY_TIMEOUT(...)`. The commons failure that prompted it is the
lock-upgrade case `Store.Transact`'s retry covers; under heavy machine load eight
writers can outlast the 3 s budget. Per C1 (preferred) the branch is dropped; per C2 the
misleading comment in `internal/platform/storage/gorm_test.go` is corrected. N1
(`_txlock=immediate` for write transactions, from a reproducer) is carried.
