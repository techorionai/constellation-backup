# Development

There is no `Makefile`. These are the commands of CI.

| Task | Command |
| ---- | ------- |
| Lint | `test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run` |
| Unit tests | `go test -race ./...` |
| Integration tests | `TESTCONTAINERS_RYUK_CONNECTION_TIMEOUT=5m TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT=5m go test -race -tags=integration -timeout 40m ./...` |

The integration tests need Docker. They build the image from the `Dockerfile`, start PostgreSQL `18.7-alpine` containers, and run the CLI in a container. The local target is a Docker volume. The S3 tests start MinIO (`bitnamilegacy/minio` with an exact tag). The test `TestP2I9_Compatibility` builds the image of `v0.1.0` from the Git tag, so the clone needs that tag. It fetches the tag if the clone has none.

## Test layout

- `resources/test/lint`: tests of the depguard rules.
- `resources/test/fakes`: fakes of the ports for unit tests.
- `resources/test/testenv`: the test environment of the integration tests.
- `resources/test/image`: the image test.
- `resources/test/integration`: the integration tests I2 to I15 of plan 001, and `TestP2I1` to `TestP2I9` of plan 002.

Each test has the test ID of the plan in its name, for example `TestU9_Retention`. The tests of plan 002 have the prefix `P2`, for example `TestP2U3_RoundTrip`.
