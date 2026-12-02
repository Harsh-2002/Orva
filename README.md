# Orva

**Run your functions fast on a Linux server you control.** Orva is open-source
Functions as a Service (FaaS). If you've used AWS Lambda or Cloudflare Workers,
the workflow is familiar: write a function, deploy it, and run it on demand.

Use JavaScript, TypeScript, or Python to handle webhooks, build small APIs, or
automate scheduled tasks. Manage deployments and see what ran from the built-in
dashboard or CLI.

[Website](https://harsh-2002.github.io/Orva/) ·
[Latest release](https://github.com/Harsh-2002/Orva/releases/latest) ·
[Documentation](https://harsh-2002.github.io/Orva/docs/)

## Install Orva

Run this on the Linux machine where you want to host Orva:

```sh
curl -fsSL https://github.com/Harsh-2002/Orva/releases/latest/download/install.sh | sh
```

The installer detects your setup. In a terminal, it offers **Docker Compose**
when available, **native Linux** (systemd or OpenRC), and **CLI only**. Without
a terminal, it defaults to Docker Compose if available, otherwise native Linux.
To choose explicitly, add `-s -- --docker`, `-s -- --bare-metal`, or
`-s -- --cli-only` after `sh`.

Open the URL printed by the installer and create your administrator account.
The default port is **8443**. To use a different port, append
`-s -- --port 8080` after `sh`. For native Linux this changes the server's
listen port; for Docker it changes the published host port.

### Just the CLI

To connect to an existing Orva server, install the CLI on Linux or macOS:

```sh
curl -fsSL https://github.com/Harsh-2002/Orva/releases/latest/download/install-cli.sh | sh
```

On Windows, use PowerShell:

```powershell
irm https://github.com/Harsh-2002/Orva/releases/latest/download/install-cli.ps1 | iex
```

The server and CLI are available for amd64 and arm64. See the
[deployment guide](docs/DEPLOYMENT.md) or the [CLI guide](docs/CLI.md#install)
for more options.

## Run your first function

In the dashboard, create a Node.js function named `hello` and paste this into
`handler.js`:

```js
exports.handler = async () => ({
  statusCode: 200,
  body: 'Hello from Orva!',
})
```

1. Click **Deploy** and wait for the build to finish.
2. Click **Install build** to make the function available.
3. Click **Run** or call the function's URL. You should get `200 OK` with
   `Hello from Orva!`.

For built-in storage or calls to other functions, enable the SDK and review the
permissions the function needs.

![Orva system overview showing recent invocations, response times, host capacity, build activity, and warm pools](docs/images/orva-dashboard.jpg)

## What you get

- A web dashboard and CLI to deploy functions, read logs, and roll back changes.
- Isolated functions that run when called over HTTP, on a schedule, or as background jobs.
- Built-in storage, secrets, and permissions for each function.
- Optional dashboard Chat and an MCP endpoint for tools like Claude Code and Cursor.

Orva uses Node.js 26 and Python 3.15.
It is under active development and best suited to homelabs and internal tools.

## Server configuration

The default installation requires no manual configuration. Set environment
variables in the native service configuration or under `environment:` in Docker
Compose. Pass startup flags to `orva serve`. For the listener, an explicit
`--host` or `--port` takes precedence over its corresponding environment variable.

### Server environment variables

| Environment variable | Default | What it controls |
| --- | --- | --- |
| `ORVA_HOST` | `0.0.0.0` | IP address or hostname for the HTTP listener. `0.0.0.0` binds all IPv4 interfaces; `127.0.0.1` binds only loopback. |
| `ORVA_PORT` | `8443` | TCP port for the HTTP listener, from `1` to `65535`. |
| `ORVA_DATA_DIR` | `~/.orva` when run directly; `/var/lib/orva` with the standard installer or Docker image | Directory for the database, function files, and runtime files. With the standard Docker image, change the mount source and keep its destination at `/var/lib/orva`. |
| `ORVA_DISABLE_USERNS` | Installer-selected; `0` in Docker | Selects nsjail's sandbox setup: `0` uses Linux user namespaces; `1` uses the file-capability fallback. |
| `ORVA_MANAGED_WITNESS_PATH` | `/etc/orva/host-witness/witness` on native Linux; `/var/lib/orva-host/witness` in Docker | Absolute path to the pre-provisioned host witness used to verify the identity of the local sealed stores. Use the same path for serving and same-owner recovery. |
| `ORVA_MANAGED_BACKUP_DIR` | Unset | Additional backup directory that Orva checks when verifying that the host witness is outside backup locations. |

### `orva serve` flags

| Flag | Default | What it controls |
| --- | --- | --- |
| `--host <address>` | `ORVA_HOST`, or `0.0.0.0` | Overrides the HTTP bind address. Accepts an IP address or resolvable hostname. Pass IPv6 addresses without brackets. |
| `--port <port>` | `ORVA_PORT`, or `8443` | Overrides the HTTP listen port. Accepts `1` through `65535`. |
| `--write-timeout <duration>` | `60s` (`90s` in the repository Compose file) | Sets the HTTP response write timeout. Accepts a positive duration such as `90s` or `2m`. For buffered function responses, the timer starts when the response is ready to write. |
| `--cors-origin <origin>` | `*` (all origins) | Sets the browser origin allow-list for REST and MCP. Repeat once per exact origin, such as `https://dashboard.example`; use `*` only by itself. |
| `--log-level <level>` | `info` | Sets the startup and server logging threshold. Accepts `debug`, `info`, `warn`, or `error`. |
| `--trusted-proxy` | Off | Uses proxy-forwarded client IPs for rate limiting. Enable it only when the listener is reachable exclusively through a trusted reverse proxy. |
| `--pprof-port <port>` | `0` (disabled) | Exposes Go profiling endpoints on `127.0.0.1` at the specified port. |

For a direct launch, these listener settings are equivalent:

```sh
ORVA_HOST=127.0.0.1 ORVA_PORT=8080 orva serve
orva serve --host=127.0.0.1 --port=8080
```

### Installer, Docker, and dashboard settings

- **Linux installer:** `--port` sets the native service's listen port or the
  Docker host's published port, depending on the install mode. Add
  `-s -- --help` after `sh` to list all installer flags.
- **Docker Compose:** Edit `ports` to change the published host port. The
  standard container listens on `8443`. Set `ORVA_IMAGE` to select an image
  in the repository Compose file.
- **Dashboard:** Set browser session lifetime under **Settings → Active sessions**
  (default: seven days).

See the [configuration guide](docs/CONFIG.md#environment-variables), the
[deployment guide](docs/DEPLOYMENT.md), or `orva serve --help` for more detail.

## Learn more

- [Write functions and use the SDK](docs/RUNTIMES.md)
- [CLI commands](docs/CLI.md) and [API and MCP reference](docs/reference.md)
- [Settings](docs/CONFIG.md), [security](docs/SECURITY.md), and [backups and upgrades](docs/OPERATIONS.md)
- [Contribute](docs/CONTRIBUTING.md) or [report an issue](https://github.com/Harsh-2002/Orva/issues)

Licensed under [Apache 2.0](LICENSE).
