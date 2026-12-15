## OAuth for ONTAP MCP server

### Prerequisites

- Issuer: Defined in the `McpAuth` section of the `ontap.yaml` [Configuration File](#configuration-file).
- Auth Token: Either provided in the `mcp.json` file for [MCP Client Integration](#mcp-client-integration) or included in any HTTP/HTTPS request using the `Authorization` header.

### Configuration File

To configure OAuth authentication and restrict unauthorized access to your MCP server, add the `McpAuth` section to your configuration file. Use the [ontap-example.yaml](https://github.com/NetApp/ontap-mcp/blob/main/ontap-example.yaml) template as a reference.

By default, the system looks for the `ontap.yaml` file in its working directory (`/opt/mcp` inside the container).

Below is a sample content of the `ontap.yaml` file:

```yaml
McpAuth:
  issuer: http://localhost:9090/realms/REALM
  audience: http://localhost:8080

Pollers:
  cluster1:
    addr: 10.0.0.1
    username: admin
    password: password
    use_insecure_tls: true
```

Below is a table describing the configuration options in the `McpAuth` section:

| Option     | Type             | Description                                                                                                                                                                                                                                                                                                                                                                                   | Default |
|------------|------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|---------|
| `issuer`   | required, string | The name of the issuer of the authentication token, used to generate the `jwks_uri` for fetching public keys. Examples: <br/> - https://AUTH0_DOMAIN (for Auth0 configuration) <br/> - http://KEYCLOAK_URL/realms/REALM (for Keycloak configuration)                                                                                                                                          |         |
| `alg`      | optional, string or list | The permitted token-signing algorithm(s) the server will accept when validating the Bearer token against the issuer's public keys. Accepts a single value (`alg: RS256`) or a list (`alg: [RS256, ES256]`). When omitted, the permitted algorithms are **derived automatically from the issuer's JWKS** (each key's `alg`, or inferred from its key type/curve; RSA keys without an explicit `alg` default to `RS256`). Set this only to override the derived set. Supported asymmetric algorithms include: <br/> - RSA Digital Signatures: `[RS256, RS384, RS512]` <br/> - RSA-PSS Digital Signatures: `[PS256, PS384, PS512]` <br/> - ECDSA (Elliptic Curve) Signatures: `[ES256, ES384, ES512]` <br/> - EdDSA (Edwards-curve) Signatures: `[EdDSA]` | derived from JWKS |
| `audience` | required, string | The expected audience allowed to access MCP tools.                                                                                                                                                                                                                                                                                                                                            |         |
| `scope`    | optional, string | The expected scope allowed to access MCP tools. The default scope is empty                                                                                                                                                                                                                                                                                                                    |         |


### MCP Client Integration

To integrate the ONTAP MCP server with your MCP client (e.g., GitHub Copilot, Claude Desktop), configure the `mcp.json` file with the `Authorization` header containing the Bearer `AUTH_TOKEN`. This enables the MCP client to connect to the MCP server using OAuth authentication.

Below is a sample content for the `mcp.json` file:

```json
{
  "servers": {
    "ontap-mcp": {
      "type": "http",
      "url": "http://your-mcp-server-ip:8080",
       "headers": {
           "Authorization": "Bearer AUTH_TOKEN"
       }
    }
  }
}
```

### MCP Specification Compliance

The ONTAP MCP server adheres to most of the mandatory requirements outlined in the MCP Authorization Specification.

#### Unique key offerings
- Discovery Endpoints - Fully compliant with RFC 9728 implementation.
- Token Audience Validation - Enforces strict security boundaries.
- Token Algorithm Validation - Enforces strict security boundaries.
- Token Scope Validation - Enforces strict security boundaries.
- WWW-Authenticate Headers - Provides proper handling of `401 Unauthorized` responses.

The OAuth Discovery endpoint is available at:
`/.well-known/oauth-protected-resource`

This endpoint provides Protected Resource Metadata for OAuth compliance.

### Delegated end-user authentication

By default, `McpAuth` decides who may reach the MCP server, and every ONTAP REST call then runs as the poller's configured identity (inline credentials, `credentials_file` or `credentials_script`).

With **delegated authentication**, ONTAP REST calls run as the signed-in user instead. For each request, ONTAP MCP exchanges the user's validated MCP token at your identity provider (IdP) for a token whose audience is ONTAP, and calls ONTAP with that token. ONTAP validates the token itself and applies its own OAuth 2.0 and RBAC configuration, so each user gets only the permissions ONTAP grants them, and ONTAP's audit log shows the real user.

```
MCP client --Bearer A (aud = MCP)--> ONTAP MCP --Bearer B (aud = ONTAP)--> ONTAP
                                        |   ^
                          exchange A    v   |  token B
                                   IdP token endpoint
```

The user's MCP token (A) is never sent to ONTAP. Token passthrough is not supported, because the [MCP specification forbids it](https://modelcontextprotocol.io/specification/2025-06-18/basic/security_best_practices#token-passthrough).

Two exchange styles are supported:

- `rfc8693`: [OAuth 2.0 Token Exchange (RFC 8693)](https://www.rfc-editor.org/rfc/rfc8693), for example Keycloak 26.2+ with standard token exchange enabled on the ONTAP MCP client.

#### Configuration

Delegated authentication is set per poller, so one ONTAP MCP server can serve delegated clusters and poller-credential clusters side by side.

```yaml
McpAuth:
  issuer: https://idp.example.com/realms/storage
  audience: https://ontap-mcp.example.com
  token_exchange:
    style: rfc8693                        # rfc8693 (default)
    client_id: ontap-mcp                  # ONTAP MCP's own client at the IdP
    client_secret_file: /run/secrets/ontap-mcp-client-secret

Pollers:
  cluster1:
    addr: 10.0.0.1
    auth_mode: delegated
    delegated_audience: https://cluster1.example.com   # the audience ONTAP's OAuth 2.0 client expects
  cluster2:                                            # unchanged: uses the poller's credentials
    addr: 10.0.0.2
    username: admin
    credentials_file: secrets/ontap.yaml
```

Options in `McpAuth.token_exchange`:

| Option               | Type             | Description                                                                                                                       | Default |
|----------------------|------------------|-----------------------------------------------------------------------------------------------------------------------------------|---------|
| `style`              | optional, string | `rfc8693`                                                                                                         | `rfc8693` |
| `token_endpoint`     | optional, string | The IdP's token endpoint. When omitted, it is taken from the issuer's `/.well-known/openid-configuration`.                         | discovered |
| `client_id`          | required, string | ONTAP MCP's client id at the IdP.                                                                                                 |         |
| `client_secret_file` | string           | Path to a file holding ONTAP MCP's client secret. Set this or `client_secret`, not both.                                          |         |
| `client_secret`      | string           | ONTAP MCP's client secret, inline. Prefer `client_secret_file`.                                                                   |         |
| `client_auth_method` | optional, string | How ONTAP MCP authenticates to the token endpoint: `client_secret_basic` or `client_secret_post`.                                 | `client_secret_basic` for `rfc8693`, `client_secret_post` for `entra_obo` |
| `timeout`            | optional, string | Timeout for each token request.                                                                                                   | `10s`   |

Options on a poller:

| Option               | Type             | Description                                                                                                                                  | Default  |
|----------------------|------------------|----------------------------------------------------------------------------------------------------------------------------------------------|----------|
| `auth_mode`          | optional, string | `poller` uses the poller's own credentials. `delegated` calls ONTAP as the signed-in user.                                                    | `poller` |
| `delegated_audience` | string           | Required with `auth_mode: delegated`. The audience requested for the ONTAP token; it must match the audience configured in ONTAP's OAuth 2.0 client. With `entra_obo`, the requested scope defaults to `<delegated_audience>/.default`. |          |
| `delegated_scope`    | optional, string | Scope requested for the ONTAP token.                                                                                                         |          |

`auth_mode` can also be set in `Defaults`. A delegated poller never uses `username`, `password`, `credentials_file` or `credentials_script`, even when it inherits them from `Defaults`.

ONTAP MCP checks the configuration at startup and refuses to start if a delegated poller has no `delegated_audience`, if `McpAuth` or `McpAuth.token_exchange` is missing, or if the token exchange settings are incomplete.

#### Behavior

- **Fails closed.** If a request has no authenticated user, the user's token has expired, or the IdP does not issue a token, the tool call fails and no request is sent to ONTAP. ONTAP MCP never falls back to the poller's credentials. The IdP's error details are logged on the server and not returned to the client.
- **No sharing between users.** Exchanged tokens are cached by a hash of the user's own MCP token, the audience and the scope. A cached token is only ever reused for the same user token, and it expires 30 seconds before the earlier of its own expiry and the user's token expiry. When delegated pollers are configured, each MCP session is also bound to the user who created it.
- **Audit.** Each new exchange is logged at info level with the user's `sub` and the audience. Tokens and secrets are never logged.

#### Prepare the IdP and ONTAP

1. In your IdP, register a client for ONTAP MCP (`client_id`) that is allowed to exchange tokens, and allow it to request tokens for the ONTAP audience. Example in Keycloak, enable **Standard token exchange** on the ONTAP MCP client.
2. Configure ONTAP to trust the IdP and accept tokens with your `delegated_audience`, using `security oauth2 client create` (ONTAP 9.14 or later). Map users or groups to ONTAP roles as described in the ONTAP documentation for OAuth 2.0.
3. Add `token_exchange` to `McpAuth` and set `auth_mode: delegated` and `delegated_audience` on the pollers that should call ONTAP as the signed-in user.
