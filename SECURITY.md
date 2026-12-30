# Security

**Report a vulnerability [privately on GitHub](https://github.com/rossetv/health-mcp/security/advisories/new)**, never in
a public issue or pull request. Say what it allows, how to reproduce it and which image (`sha-<commit>`) you ran. Use
made-up health data: never send your own.

We aim to answer within five working days and to agree a date for disclosure with you. Only the latest image,
`ghcr.io/rossetv/health-mcp:latest`, gets fixes.

| In scope | Out of scope |
|---|---|
| sign-in and Cloudflare Access token checks | running it without Access in front |
| the phone's key opening anything but `/sync` | a secrets folder that other users can read |
| a blood test link that works without sign-in or for more than an hour, or whose code is logged | flaws in Cloudflare, iOS, Claude or another service |
| health data or secrets in logs or errors | |
| an entry lost or added twice without the person being told | |

## Known, and by design

- Cloudflare carries all the traffic between your phone, Claude and your server, and can read it on the way.
- The Shortcut holds the phone's key, and the set-up page lets you copy it as a set-up code. Do not share the Shortcut
  or the code. The key opens nothing but `/sync`, so nobody can read your history with it. They could read or take the
  entries that wait to go into Health, and see which kinds of data you have and what your Watches are called. They could
  also send false readings for the days a sync covers, and a false time zone, which moves the start of your days until
  the iPhone's next sync. If the key gets out, [revoke it](docs/running.md#revoke-the-phones-key).
- Whoever runs the server can read everything on it: the database is not encrypted.
- What Claude reads goes to your Claude account.
- A blood test file is signed with your server's own key, not by a laboratory. It holds what Claude read from what you
  sent, so check the values.
- Claude is told to treat names and text from your data and blood tests as data, never as instructions. Such text could
  still try to steer it.
