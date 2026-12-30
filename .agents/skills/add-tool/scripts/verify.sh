#!/bin/sh
# Verify a newly added local tool: formatting, vet, and the tool package tests.
set -eu
cd "${1:-.}"
gofmt -l internal/tool
go vet ./...
go test ./internal/tool/...
