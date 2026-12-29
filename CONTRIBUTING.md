# Contributing to viridarius/treesitter

Thank you for your interest in contributing to viridarius/treesitter!

## Prerequisites

- Go — the minimum version is the one stated in [README.md](README.md) (Requirements).

## Building & Testing

```bash
go build ./...                  # build all packages
go test ./...                   # run all tests
go test -v -run TestName        # run a single test
go test -cover ./...            # check coverage
go test -bench=. -benchmem ./... # run benchmarks
```

## Code Style

- Run `go fmt ./...` before every commit
- Follow standard Go naming conventions
- Exported types and functions must have doc comments
- Zero CGO; new third-party dependencies need maintainer approval

## Pull Request Workflow

1. Fork and create a feature branch:
   ```bash
   git checkout -b feat/my-feature
   ```
2. Make changes, add tests
3. Verify:
   ```bash
   go fmt ./...
   go build ./...
   go test ./...
   ```
4. Push and open a pull request against `main`

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
```
feat: add incremental reparse
fix: reject out-of-range edit offset
docs: describe the query predicate contract
```

## Changelog

Do not edit `CHANGELOG.md` in a pull request. The maintainer writes the `[Unreleased]` entry at merge or at
release preparation and credits you there (`(#123, by @you)`).

## License

By contributing, you agree that your contributions will be licensed under the [MIT License](LICENSE).
