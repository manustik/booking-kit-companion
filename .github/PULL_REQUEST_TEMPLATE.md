## Summary

<!-- What does this PR change and why? -->

## Checklist

- [ ] `gofmt -l .` prints nothing
- [ ] `go vet ./...` passes
- [ ] `go test -race ./...` passes
- [ ] `govulncheck ./...` passes (or the change contains no new dependencies/imports)
- [ ] Safety: no secrets, tokens or real customer data committed; new inputs are bounded
- [ ] Docs/README updated when behaviour or configuration changes
- [ ] Commit signed off (`git commit -s`)
