# Installation

The ONTAP MCP Server is distributed as a Docker container image, or you can build it from source.

For Kubernetes deployments, use the official Helm chart documented in [Deploy on Kubernetes with Helm](helm.md).

## Container Images

ONTAP MCP Server is available as pre-built container images:

| Image                              | Description               |
|------------------------------------|---------------------------|
| `ghcr.io/netapp/ontap-mcp:latest`  | Stable release version    |
| `ghcr.io/netapp/ontap-mcp:nightly` | Latest development builds |

## MCP Client Integration

To integrate the ONTAP MCP server with your MCP client (e.g., GitHub Copilot, Claude Desktop), configure your `mcp.json` file to connect to the MCP server.

Start the ONTAP MCP server:

```bash
docker run -d \
  --name ontap-mcp-server \
  -p 8083:8083 \
  -v /path/to/your/ontap.yaml:/opt/mcp/ontap.yaml \
  ghcr.io/netapp/ontap-mcp:latest \
  start --port 8083 --host 0.0.0.0
```

If you only want to bind to localhost, omit the `--host` option.

See [Configuration File](#configuration-file) below for details on preparing `ontap.yaml`.

Then configure your mcp.json:

```json
{
  "servers": {
    "ontap-mcp": {
      "type": "http",
      "url": "http://your-server-ip:8083"
    }
  }
}
```

## Building from Source

### Prerequisites

- Go(check `.go.env` in the repository root for the exact required version)
- Git
- [Just](https://just.systems/)
- Docker (optional, for building Docker images)

### Clone the Repository

First, clone the ontap-mcp repository:

```bash
git clone https://github.com/NetApp/ontap-mcp.git
cd ontap-mcp
```

### Build Docker Image

Build your own Docker image from source:

```bash
# Build the Docker image using make (creates ontap-mcp:latest by default)
just docker-build

# Or specify a custom tag
just docker-build DOCKER_TAG=ontap-mcp:local
```

Alternatively, build directly with Docker:

```bash
# From the ontap-mcp repository root
docker build -f Dockerfile -t ontap-mcp:local .
```

### Running the Built Docker Image

After building, use your local image in your MCP client configuration. See [MCP Client Integration](#mcp-client-integration) above for configuration examples - just replace `ghcr.io/netapp/ontap-mcp:latest` with your local image tag (e.g., `ontap-mcp:local`).

## Configuration File

The server requires a YAML config file that defines which ONTAP clusters to connect to.
By default, it looks for `ontap.yaml` in its working directory (`/opt/mcp` inside the container).

Create your config file based on the [ontap-example.yaml](https://github.com/NetApp/ontap-mcp/blob/main/ontap-example.yaml) template:

```yaml
Pollers:
  cluster1:
    addr: 10.0.0.1
    username: admin
    password: password
    use_insecure_tls: true
```

Mount it into the container using `-v`:

```bash
docker run -d \
  --name ontap-mcp-server \
  -p 8083:8083 \
  -v /path/to/your/ontap.yaml:/opt/mcp/ontap.yaml \
  ghcr.io/netapp/ontap-mcp:latest \
  start --port 8083 --host 0.0.0.0
```

## Logs

To view the MCP server logs:

```bash
docker logs <container-id>
```

## Configuration

For complete configuration options and environment variables, run:

```bash
docker run --rm ghcr.io/netapp/ontap-mcp:latest start --help
```

This displays all available environment variables with descriptions, authentication options, and advanced settings.

Some commonly used flags:

| Flag                | Description                                                                                                                                                                                                                                                                                                                                                                                                                                         |
|---------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `--read-only`       | Disable all mutating operations. Only read-only tools are registered.                                                                                                                                                                                                                                                                                                                                                                               |
| `--list-deadline`   | Time limit for `list_registered_clusters`, default `20s`. Clusters that have not answered by then are reported as `timeout`, and clusters it had no time to check as `not checked: deadline reached`. Errors are cached for 5 minutes, so a fixed cluster (for example a newly added account that was returning `HTTP 401`) keeps showing the old error until then or until the server restarts.                                                    |
| `--list-concurrency`| How many clusters `list_registered_clusters` checks at once, default `50`. Each check can run a credentials script, so lower it if the script calls a rate-limited service. It limits only `list_registered_clusters`: other tool calls can still run credentials scripts in parallel.                                                                                                                                                              |
| `--stateless`       | Keep no per-client MCP sessions (default). Set `--stateless=false` only if your MCP client needs sessions; don't use it behind proxies or gateways that drop session headers.                                                                                                                                                                                                                                                                       |
| `--json-response`   | Respond with application/json instead of text/event-stream. Required when deploying behind proxies or gateways that do not relay SSE/chunked responses, e.g. on-premises data gateways.                                                                                                                                                                                                                                                             |
| `--session-timeout` | With `--stateless=false`, close sessions that have been idle this long (default `24h`, `0` never closes them).                                                                                                                                                                                                                                                                                                                                      |
| `--inspect-traffic` | Log all MCP HTTP request and response bodies for debugging.                                                                                                                                                                                                                                                                                                                                                                                         |
| `--tool-mode`       | Control which mutating tool naming convention is exposed. One of `legacy` (separate `update_*`/`delete_*` tools), `multiplex` (default - combined `modify_*` tools), or `both` (registers both conventions). Can also be set via the `TOOL_MODE` environment variable. <br/>  **Note:** `tool-mode` with value `multiplex` would reduce MCP tool count. `legacy` and `both` are deprecated and will be removed in the next release, use `multiplex` |

## Checking the Version

```bash
docker run --rm ghcr.io/netapp/ontap-mcp:latest --version
```

Or if the container is already running:

```bash
docker logs ontap-mcp-server 2>&1 | grep "ontap-mcp version"
```

## Next Steps

- Explore [Prepare ONTAP](prepare-ontap.md)
- Explore [Usage Examples](examples.md)
