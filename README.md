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

![Orva dashboard showing recent invocations, response times, host capacity, and build activity](docs/images/orva-dashboard.png)

## What you get

- A web dashboard and CLI to deploy functions, read logs, and roll back changes.
- Isolated functions that run when called over HTTP, on a schedule, or as background jobs.
- Built-in storage, secrets, and permissions for each function.
- Optional dashboard Chat and an MCP endpoint for tools like Claude Code and Cursor.

Orva uses Node.js 26 and Python 3.15.
It is under active development and best suited to homelabs and internal tools.

## Environment variables

You don't need to set any environment variables for a default install. The
server supports the nine optional variables below. Native installs can set
them in the service configuration; Docker deployments can set them under
`environment:`. To change only the Docker host port, use the installer's
`--port` option or edit the Compose `ports` mapping.

### Common server settings

| Server variable | What it controls |
| --- | --- |
| `ORVA_HOST` | HTTP bind address (default `0.0.0.0`, all IPv4 interfaces). `serve --host` overrides it. |
| `ORVA_PORT` | HTTP listen port (default `8443`). `serve --port` overrides it. |
| `ORVA_DATA_DIR` | Where Orva stores its database and runtime files. With the standard Docker image, change the host volume or bind mount source and keep the container path `/var/lib/orva`. |
| `ORVA_LOG_LEVEL` | Log level: `debug`, `info` (default), `warn`, or `error`. |
| `ORVA_TRUSTED_PROXY` | Trust forwarded client addresses (default: `false`). Enable only behind a trusted proxy that supplies `X-Forwarded-For`. |

For longer HTTP responses, use `orva serve --write-timeout=90s` (default `60s`).
For a direct launch, these two commands are equivalent:

```sh
ORVA_HOST=127.0.0.1 ORVA_PORT=8080 orva serve
orva serve --host=127.0.0.1 --port=8080
```

Restrict browser origins with `orva serve --cors-origin=https://dashboard.example`;
repeat the flag for multiple origins.

### Advanced deployment and diagnostics

Leave these unset for a standard install. The installers handle witness
placement and cgroup delegation. See [Configuration](docs/CONFIG.md#host-storage-and-delegation)
for custom installations.

| Server variable | What it controls |
| --- | --- |
| `ORVA_DISABLE_USERNS` | Set to `1` only for hosts that require nsjail's file-capability fallback. |
| `ORVA_MANAGED_WITNESS_PATH` | Override the path to the private host witness. |
| `ORVA_MANAGED_BACKUP_DIR` | Additional backup directory that must not contain the host witness. |
| `ORVA_MANAGED_WORKLOAD_PARENT` | Override the delegated `orva.workers` cgroup path. |

Set browser session lifetime in **Settings → Active sessions**. The default is seven days.
For local Go profiling, use `orva serve --pprof-port 6060`.
Set `ORVA_IMAGE` in Compose to select a different image.

Installer settings are separate. The Linux installer accepts `ORVA_PORT`,
`ORVA_DATA_DIR`, `ORVA_PREFIX`, `ORVA_COMPOSE_DIR`, and `ORVA_DOCKER_RUNTIME`
for the applicable install mode. The standalone CLI installers accept
`ORVA_VERSION` and `ORVA_REPO`; use `ORVA_CLI_PATH` on Linux/macOS or
`ORVA_CLI_DIR` on Windows to change the destination.

See [Configuration](docs/CONFIG.md#environment-variables) for exact defaults
and examples, or pass `-s -- --help` after `sh` for all Linux installer options.

## Learn more

- [Write functions and use the SDK](docs/RUNTIMES.md)
- [CLI commands](docs/CLI.md) and [API and MCP reference](docs/reference.md)
- [Settings](docs/CONFIG.md), [security](docs/SECURITY.md), and [backups and upgrades](docs/OPERATIONS.md)
- [Contribute](docs/CONTRIBUTING.md) or [report an issue](https://github.com/Harsh-2002/Orva/issues)

Licensed under [Apache 2.0](LICENSE).
