# Contributing

Thanks for helping. Keep changes small and focused.

- **Commits** follow [Conventional Commits](https://www.conventionalcommits.org/)
  (`feat:`, `fix:`, `docs:`, `test:`, `build:`, `ci:`, `chore:`). Release notes
  and versions are generated from them by release-please.
- **Dependencies**: the module uses the Go standard library only. Please do not
  add third-party modules.
- **Tests**: every behaviour change comes with a test. Rendering changes must
  update the golden test in `internal/render`.
- **Before opening a pull request**, run:

  ```sh
  make lint   # gofmt, go vet, staticcheck, actionlint
  make test   # go test -race
  make vuln   # govulncheck
  ```

- GitHub Actions are pinned by full commit SHA with a version comment.
