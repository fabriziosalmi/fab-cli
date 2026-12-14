# Contributing

Issues and pull requests are welcome. For a vulnerability, use the [private form](https://github.com/fabriziosalmi/fab-cli/security/advisories/new), not an issue.

For anything larger than a fix, open an issue first: `fab` is kept small, and it is better to hear a no before writing the code.

## How changes get in

Development happens in a private repository, and `main` here gets one commit per release. A pull request that is accepted is applied there with you as its author or co-author, and comes out with the next release. It is then closed with a link to that release, so it may show as closed and not as merged.

## What a change has to keep

1. **No dependencies.** The Go standard library only.
2. **No network unless asked.** A command that needs it stops without `--online`.
3. **No false success.** What could not be checked is said, and is never a pass.
4. **No shell.** The commands of the dictionary run as a list of arguments.
5. **The documents are a promise.** [CONTRACT.md](CONTRACT.md) changes together with the behaviour it describes.

## Before you open a pull request

```sh
gofmt -l .         # prints nothing
go vet ./...
make test-race
make test-e2e
```

Every fix comes with a test that fails without it: take the fix out, see the test fail, put it back. The CI runs the same on Ubuntu and macOS, with Go 1.25 and the latest one.

A new command of the dictionary follows [docs/RECIPES_SPEC.md](docs/RECIPES_SPEC.md). `make test-recipes` runs all of them against the programs on your machine, and uses the network.

Commits follow [Conventional Commits](https://www.conventionalcommits.org), and the subject says what `fab` does after the change: `fix(today): a machine without repositories is not a quiet day`.
