#!/bin/sh
# Builds the Windows programs into dist/.
set -e
cd "$(dirname "$0")"
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
go test ./...
for p in connector keygen mocktally; do
  GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "dist/$p.exe" "./cmd/$p"
done
mv dist/connector.exe dist/GOLTallyConnector.exe
