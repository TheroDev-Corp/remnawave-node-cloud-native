# Xray outbound configuration compatibility

`xray-outbound-compat.patch` targets Xray v26.12.22 at
`cb0b20ee851d7fd68a903756b0c6ae3cd6486349`. It restores the single-server
outbound settings used by Remnawave with v26.11.9. The node still sends
the panel's JSON unchanged. Xray maps the following settings into its
current builders before transport security checks run.

| Protocol | Endpoint | Credentials |
| --- | --- | --- |
| VLESS, VMess | `settings.vnext[0]` | Exactly one entry in `users` |
| HTTP, SOCKS | `settings.servers[0]` | Zero or one entry in `users` |
| Trojan, Shadowsocks | `settings.servers[0]` | Directly on the endpoint |

As in v26.11.9, a flat `settings.address` takes precedence. An explicit
HTTP or SOCKS user with an empty username still creates an account.
HTTP headers belong in `settings`.

Use an address on the single nested endpoint. Empty or missing addresses,
null user entries and unexpected user lists on Trojan or Shadowsocks are
rejected. Legacy VLESS users cannot set `reverse` and Trojan servers
cannot set a nonempty `flow`. Current upstream transport and account
validation still applies.

## Multiplexing on v26.12.22

Xray ignores legacy `outbound.mux` even with `"enabled": true`. It logs
a warning and `xray run -test` can still report `Configuration OK`.
Clients relying on this setting alone can open more outbound connections
because they no longer share a VLESS or VMess session.

To enable native VLESS or VMess multiplexing, configure
`settings.multiplex` on the outbound. For example, the panel contract
test sets `"multiplex": {"maxInnerConns": 8}` inside `settings` and
verifies that two TCP downloads share one VLESS connection. Review each
legacy mode separately. The patch does not translate old mux options.
XHTTP transport mode selection, including `stream-one`, remains separate
from this setting.

## Verification

Run these checks in a clean checkout of the pinned Xray commit with
`PATCHES` set to the absolute path of this directory.

```sh
git apply "$PATCHES/xray-ratelimit.patch"
git apply "$PATCHES/xray-outbound-compat.patch"
go test -p 1 ./infra/conf -run 'Test(LegacyOutbound|VMessOutbound|VLessOutbound|SocksOutbound|OutboundMultiplexConfig)' -count=1
```
