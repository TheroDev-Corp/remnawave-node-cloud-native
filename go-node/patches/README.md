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
HTTP headers and the current VLESS and VMess `multiplex` option belong
in `settings`. The patch leaves legacy `mux` handling to v26.12.22.

Use an address on the single nested endpoint. Empty or missing addresses,
null user entries and unexpected user lists on Trojan or Shadowsocks are
rejected. Legacy VLESS users cannot set `reverse` and Trojan servers
cannot set a nonempty `flow`. Current upstream transport and account
validation still applies.

Run these checks in a clean checkout of the pinned Xray commit with
`PATCHES` set to the absolute path of this directory.

```sh
git apply "$PATCHES/xray-ratelimit.patch"
git apply "$PATCHES/xray-outbound-compat.patch"
go test -p 1 ./infra/conf -run 'Test(LegacyOutbound|VMessOutbound|VLessOutbound|SocksOutbound|OutboundMultiplexConfig)' -count=1
```
