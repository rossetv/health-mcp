# Install

You need a server with Docker, a domain on Cloudflare, a Mac with Go and an iPhone with iOS 27. The steps below use
`health.example.com`: put your own host in its place.

The iPhone must be set to English: a sync refuses data under type names in another language.

## 1. Make the doors in Cloudflare

In Cloudflare Zero Trust:

1. Create a service token, the phone's key, under Access controls, Service credentials. Set its duration so
   that it never expires: the default is one year, and when a token expires, the phone stops syncing. Copy its Client ID
   and Client Secret: the secret is shown only once.
2. Under Access controls, Access settings, turn on **Strict service token authentication**. It holds for your whole
   organisation: from then on a service token gets in only through a policy with the action Service Auth, so change
   any other application that lets one in first.
3. Create three self-hosted applications.

| Application | Policy |
|---|---|
| `health.example.com` | Allow your own e-mail address |
| `health.example.com/mcp` | Allow your own e-mail address, and turn on **Managed OAuth** under Advanced settings |
| `health.example.com/sync` | Service Auth, including that one service token and nothing else |

Note the Application Audience (AUD) tag of each, and your team's host, such as `example.cloudflareaccess.com`.

For the zone, add a cache rule that bypasses the cache for this host, and keep Always Online off, so that Cloudflare
does not keep your data.

## 2. Settings and secrets

Make a folder on the server, copy [`deploy/docker-compose.example.yml`](../deploy/docker-compose.example.yml) into it
as `docker-compose.yml`, and fill in its settings:

| Setting | Value |
|---|---|
| `HEALTH_SITE` | `https://health.example.com`, lower case, nothing after the host |
| `HEALTH_ACCESS_TEAM` | `example.cloudflareaccess.com` |
| `HEALTH_AUDIENCE_SITE` | the audience tag of the whole-site application |
| `HEALTH_AUDIENCE_MCP` | the one for `/mcp` |
| `HEALTH_AUDIENCE_SYNC` | the one for `/sync`; all three must differ |
| `HEALTH_OWNER` | your e-mail address as you sign in to Access; several with commas between |
| `HEALTH_TIME_ZONE` | a name such as `Europe/London` |
| `HEALTH_OFF` | optional: kinds to stop reading or adding, such as `read:heart_rate log:water` |

The kinds' names are in [`internal/kinds/kinds.go`](../internal/kinds/kinds.go).

Beside the compose file, make the folder `secrets` with two files:

- `phone-key`: the service token's Client ID and Client Secret, on one line with a space between.
- `person.json`: the name and date of birth that a blood test file carries, such as
  `{"given": "Alex", "family": "Sample", "birth_date": "1990-01-31"}`.

Both must be readable by user 65532, which the server runs as:

```
sudo chown 65532 secrets/phone-key secrets/person.json
sudo chmod 400 secrets/phone-key secrets/person.json
```

Both are read each time they are needed, so a change needs no restart.

## 3. Start it

```
docker compose up -d
docker compose logs health-mcp
```

The log names an environment setting that is missing or wrong. A missing or malformed `phone-key` shows there once you
open the set-up page, and a wrong `person.json` only once you open a blood test link.

The server speaks plain HTTP on `127.0.0.1:8080`: put a Cloudflare Tunnel, or your own proxy, in front of it, and
publish the host name only once the three applications exist. It must be able to reach your team's host, where the
Access keys are. A proxy of your own must take bodies of 25 MB, and should neither log the paths under `/labs/`, which
are the blood test links, nor write bodies to disk.

## 4. Sign the Shortcut

iOS takes only a signed Shortcut, and a Mac signs it:

```
git clone https://github.com/rossetv/health-mcp
cd health-mcp
go run ./cmd/make-shortcut -o unsigned.shortcut
shortcuts sign --mode anyone --input unsigned.shortcut --output health.shortcut
```

The file holds no address or key. Copy `health.shortcut` to the server's folder, make it readable (the Mac signs it for
your user alone, and the server runs as another) and put it in the data folder:

```
chmod 644 health.shortcut
docker compose cp health.shortcut health-mcp:/data/health.shortcut
```

## 5. Set up the phone

On the iPhone, open `https://health.example.com`, sign in and follow the set-up page. It has every step on the phone,
connecting Claude included.

The Shortcut syncs when the Claude Duet app (Anthropic's, in the App Store) or the Health app opens or closes, and every
two hours from 08:00 to 22:00. These rows arrive switched off: switch each on once. To use another app, tap its name in the
first row, or add the Claude app with **+**.

The page first offers to take an export of your Health history. It is optional, and you send it once and never again. It
brings the years before today and tells the server which kinds of data you have. An export dated more than an hour
ahead of the server's clock is refused: check the date and time on both.

Without it the first sync brings only your steps of the last few days. Once Claude is connected, tell it which other
[kinds](data.md#the-kinds) your Health holds, then run the Shortcut once more by hand. Syncs do not fetch your older
history: they go back a few days, and about a month for weight, sleep and the like.

## Update

On the server:

```
docker compose pull
docker compose up -d
```

This leaves the Shortcut as it was. Keep `unsigned.shortcut` from step 4. After an update, build it again beside the old
one, on the Mac, in `health-mcp`:

```
git pull
go run ./cmd/make-shortcut -o new.shortcut
cmp unsigned.shortcut new.shortcut
```

If `cmp` prints nothing, you are done. If it reports a difference, rename `new.shortcut` to `unsigned.shortcut`, then
sign and copy it as in step 4. On the iPhone, delete Health Sync and its file in Downloads, and follow steps 2 to 4 of
the set-up page.

## Back up

The data folder, `/data`, holds the database, the key that signs blood test files and the Shortcut. Its folder
`import` holds a Health export while it is being read: leave it out. Stop the server, so that the database is not
copied halfway through a write:

```
docker compose stop health-mcp
docker run --rm --volumes-from "$(docker compose ps -aq health-mcp)" -v "$PWD":/out alpine \
  tar czf /out/health-backup.tar.gz -C /data --exclude=./import .
docker compose start health-mcp
```

The archive is your health data: keep it as safe as the server. Keep a copy of `secrets` too.

To restore, which replaces everything in the data folder:

```
docker compose stop health-mcp
docker run --rm --volumes-from "$(docker compose ps -aq health-mcp)" -v "$PWD":/out alpine \
  sh -c 'rm -rf /data/* && tar xzf /out/health-backup.tar.gz -C /data'
docker compose start health-mcp
```

## Revoke the phone's key

If the phone or the Shortcut is lost or shared, give the key a new secret. In Cloudflare, under Access controls, Service
credentials, Service Tokens, open the token's three dots, choose **Rotate secret**, then *Revoke immediately*, and
**Rotate**, and copy the new Client Secret, which is shown once. The old one stops within seconds: the phone's syncs are
refused, and Claude goes on working. Cloudflare does not delete a token that the `/sync` policy still uses.

To sync again, run `sudo tee secrets/phone-key >/dev/null`, type the Client ID, which stays the same, a space and the new
Client Secret, press Enter, then Ctrl+D.
Then copy the set-up code from the set-up page again, tap **Edit** on Health Sync in Shortcuts and paste the code over
the old one in the first box, **Text**. The automations stay as they are. On a new phone, follow the set-up page instead.

If you download the Shortcut again while the old file is still in Downloads, the new one is named Health Sync 2. Keep one:
switch the automations on in it and delete the other.
