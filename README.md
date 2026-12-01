# Orva

If you know AWS Lambda or Cloudflare Workers, the idea is familiar: write a
function and run it when you need it. Orva is a fast, self-hosted
Functions-as-a-Service platform. Run your function on your own server in
JavaScript, TypeScript, or Python for webhooks, small APIs, and scheduled tasks.

[Website](https://harsh-2002.github.io/Orva/) ·
[Latest release](https://github.com/Harsh-2002/Orva/releases/latest) ·
[Documentation](https://harsh-2002.github.io/Orva/docs/)

## What you get

- A web dashboard and CLI to deploy functions, read logs, and roll back changes.
- Isolated functions that run when called over HTTP, on a schedule, or as background jobs.
- Built-in storage, secrets, and permissions for each function.
- Optional dashboard Chat and an MCP endpoint for tools like Claude Code and Cursor.

Orva uses Node.js 26 and Python 3.15.
It is under active development and best suited to homelabs and internal tools.

## Get started

With Docker and Docker Compose installed:

```sh
curl -fsSL https://raw.githubusercontent.com/Harsh-2002/Orva/main/docker-compose.yml -o docker-compose.yml
docker compose up -d
```

Open **http://localhost:3000** and create your administrator account. For a
Linux install without Docker, see the [deployment guide](docs/DEPLOYMENT.md).
For the standalone CLI, see the [CLI installation guide](docs/CLI.md#install).

**Upgrading an older installation?** If it still uses legacy mode, follow the
[offline enrollment guide](docs/OPERATIONS.md#offline-legacy-enrollment)
before starting the new version.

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

## Learn more

- [Write functions and use the SDK](docs/RUNTIMES.md)
- [CLI commands](docs/CLI.md) and [API and MCP reference](docs/reference.md)
- [Settings](docs/CONFIG.md), [security](docs/SECURITY.md), and [backups and upgrades](docs/OPERATIONS.md)

Licensed under [Apache 2.0](LICENSE).
