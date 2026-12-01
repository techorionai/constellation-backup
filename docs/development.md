# Development

There is no `Makefile`. These are the commands of CI.

| Task | Command |
| ---- | ------- |
| Lint | `test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run` |
| Unit tests | `go test -race ./...` |
| Integration tests | `TESTCONTAINERS_RYUK_CONNECTION_TIMEOUT=5m TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT=5m go test -race -tags=integration -timeout 40m ./...` |

The integration tests need Docker. They build the image from the `Dockerfile`, start PostgreSQL `18.7-alpine` containers, and run the CLI in a container. The local target is a Docker volume.

## Test layout

- `resources/test/lint`: tests of the depguard rules.
- `resources/test/fakes`: fakes of the ports for unit tests.
- `resources/test/testenv`: the test environment of the integration tests.
- `resources/test/image`: the image test.
- `resources/test/integration`: the integration tests I2 to I15.

Each test has the test ID of the plan in its name, for example `TestU9_Retention`.
