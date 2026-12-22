# Security policy

## Credential exposure in Git history

Early commits of this repository published `sni spoofing/spoof_config.txt`, a
dump of proxy subscription links containing live server addresses and
passwords (about 6,600 lines). The file is no longer tracked, and
`export-source.bat` excludes it, but copies remain reachable in the public Git
history at commits `212aa6bc` and `4dbecb4b`. Removing a file from the current
tree does not remove it from clones, forks, caches or archives that already
have it.

**Treat every credential that appeared in that file as published.** Rotate the
affected proxy/server passwords, UUIDs, subscription URLs and tokens, and
reissue any subscription that embedded them. If the same credentials or tokens
were reused for other services, rotate those as well and review server access
logs for unexpected use. Deleting the file or rewriting history is not a
replacement for rotation: once a secret has been exposed publicly, only
revoking and replacing it makes it safe again.

## Reporting a vulnerability

Please do not open a public issue for an unpatched vulnerability or include
live credentials, subscription URLs, access tokens or private server details
in a report. Use GitHub's private security advisory channel on this repository
instead, and include only the minimum information needed to reproduce the
problem. Use reserved example domains/IPs and synthetic credentials in any
snippet.

## Handling secrets in this repository

- Never commit or paste real subscription exports, `spoof_config.txt`, config
  dumps, proxy links, tokens, private keys or logs that contain them. Test
  fixtures must use reserved placeholders (`node.example`, `2001:db8::`,
  `198.51.100.7`) and invented credentials.
- `export-source.bat` refuses to mark an export GitHub-ready while any file in
  it is a one-link-per-line proxy list. Keep that guard in place when adding
  export paths.
- Stored credentials in `config.json` are encrypted at rest with Windows DPAPI
  on supported builds, but that only protects the local file; it does not make
  a credential that was committed or shared safe. Profile credentials,
  subscription URLs and Aether commands can also appear in logs if a tool
  prints them raw, so redact before sharing diagnostics.
- If a sensitive value is committed by mistake, rotate it first, then remove
  it from the tree. Coordinate any history rewrite with forks/clones and note
  that existing copies cannot be recalled.
