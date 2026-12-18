# Configure project credentials

Run setup inside the project directory after `dwellir auth login`.
Use `--device-code` during login when a browser cannot reach the terminal's localhost callback.

```sh
dwellir project setup --chain ethereum --network mainnet --create-key my-project
```

Setup creates organization keys by default. Use `--key-name my-project` to retrieve an enabled organization key.
To write only the key, run `dwellir keys env my-project`. It uses the same file rules as setup.
Key names must be unique. Setup rejects ambiguous endpoints; specify `--node-type` when needed.
For a new personal key, add `--scope personal` to `--create-key`.
Setup saves the secret and builds the URLs from the creation response.
Choose a new name. Setup cannot reuse a personal key because later reads return a masked value.

Use `dwellir endpoints list` to discover chain and network names.

Setup writes `.env` with mode 0600 and adds an ignore rule.
Use `--env-file .env.local` for frameworks that expect that filename.
Tracked files and unreadable Git indexes are rejected before creating a key.
Existing Dwellir values require `--replace`.
Unrelated single-line settings are preserved. Multiline environment values require manual configuration.

The file contains `DWELLIR_API_KEY`, `DWELLIR_RPC_URL`, `DWELLIR_WSS_URL`, and `DWELLIR_GRPC_TARGET`.
`DWELLIR_GRPC_TARGET` is the gRPC dial target `<host>:443`. It contains no key.
A gRPC client connects with TLS and sends `DWELLIR_API_KEY` in the `x-api-key` metadata header.
Unsupported transports receive empty values, preventing stale URLs after replacement.
Command output reports the filename and configured transports without credentials.
Never print the environment file or commit it.

By default, `--create-key` reuses an enabled organization key with the same unique name.
Quota flags must match an existing key's quotas or setup stops.
Update quotas separately when that change is intended.
A later filesystem failure can leave a newly created key in the account.
Check `dwellir keys list` before retrying. To recover a personal key, run `dwellir keys rotate <id> --yes --env-file .env`.
Update the URLs separately after rotation.

Device login requires the coordinated Marly and dashboard releases.
The existing local callback remains available with `dwellir auth login`.
