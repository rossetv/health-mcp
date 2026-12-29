# Contributing

Pull requests are welcome. For anything big, open a draft first so we can agree on the approach.
Report security problems [privately](SECURITY.md).

## Run and check

| Command | Does |
|---|---|
| `go run ./cmd/dev` | runs the server on http://127.0.0.1:8080 with a pretend sign-in and made-up data |
| `make check` | secret scan, gofmt, vet, lint and tests |
| `make hooks` | runs `make check` and the secret scan before each push |

You need the Go version in [`go.mod`](go.mod), with `gitleaks` and `golangci-lint` on your `PATH`.

## Send it

- Branch from `main`, with one logical change per pull request.
- Sign your commits.
- Write [Conventional Commits](https://www.conventionalcommits.org/): `fix(phone): take weights in grams`.
- Test new behaviour, and add a regression test for a bug fix.
- Use only made-up health data, names and addresses in tests, examples and pictures, never yours or anyone's.
- For a bug, say which image (`sha-<commit>`) you ran, and leave health data and secrets out of the logs.
