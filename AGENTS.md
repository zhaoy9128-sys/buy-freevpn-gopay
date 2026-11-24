# Go payment project

Run `go test ./...` and `go vet ./...` before releasing changes. Commit and push code to the private GitHub repository before deploying the matching commit. Keep server credentials, Stripe keys, database exports, customer data and build binaries outside Git. Use the Stripe sandbox for payment tests and keep its events and notifications isolated from production.
