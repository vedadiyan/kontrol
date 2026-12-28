# Contributing

Everyone who takes part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

Report bugs, ask questions and suggest features in [issues](https://github.com/vedadiyan/kontrol/issues). Discuss larger changes there first. Report vulnerabilities as described in [SECURITY.md](SECURITY.md).

## Pull requests

Before opening a pull request, run:

    gofmt -l .
    go vet ./...
    go test -race -cover -coverpkg=./... ./...

Every type, function and method needs a documentation comment, including those that are not exported. Total test coverage must stay at 90% or more. Add user-visible changes to `CHANGELOG.md`.

[Architecture](docs/architecture.md#adding-a-filter) describes how to add a filter. It also needs an entry in `docs/configuration.md`, and tests for mistakes in its settings.

## Sign-off

Every commit must be signed off, which certifies that you may submit it under the [Developer Certificate of Origin](https://developercertificate.org):

    git commit -s

This adds a line with your name and email address:

    Signed-off-by: Jane Doe <jane@example.com>
