# Orva

If you know AWS Lambda or Cloudflare Workers, the idea is familiar: write a
function and run it when you need it. Orva is a fast, self-hosted
Functions-as-a-Service platform. Run your function on your own server in
JavaScript, TypeScript, or Python for webhooks, small APIs, and scheduled tasks.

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

Once the server is running, open the URL printed by the installer (port **8443**
by default) and create your administrator account.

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

Create a Node function in the dashboard and paste this into `handler.js`:

```js
exports.handler = async () => ({
  statusCode: 200,
  body: 'Hello from Orva!',
})
```

Click **Deploy**, wait for the build, then click **Install build**. Use **Run**
in the editor or call the function's URL. For storage or calls to other functions,
enable the SDK and review the permissions the function needs.

## What you get

- A web dashboard and CLI to deploy functions, read logs, and roll back changes.
- Isolated functions that run when called over HTTP, on a schedule, or as background jobs.
- Built-in storage, secrets, and permissions for each function.
- Optional dashboard Chat and an MCP endpoint for tools like Claude Code and Cursor.

Orva uses Node.js 26 and Python 3.15.
It is under active development and best suited to homelabs and internal tools.

## Learn more

- [Write functions and use the SDK](docs/RUNTIMES.md)
- [CLI commands](docs/CLI.md) and [API and MCP reference](docs/reference.md)
- [Settings](docs/CONFIG.md), [security](docs/SECURITY.md), and [backups and upgrades](docs/OPERATIONS.md)

Licensed under [Apache 2.0](LICENSE).
