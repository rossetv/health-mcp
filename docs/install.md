# Install

You need:

- an iPhone with iOS 27, set to English: data under type names in another language is refused
- Claude on that iPhone, with an account that can add custom connectors
- a server with Docker
- a domain on Cloudflare
- a Mac with Go, to sign the Shortcut

Wherever `health.example.com` stands below, put your own host.

## 1. Set up the doors in Cloudflare

![Three doors of health.example.com behind Cloudflare Access, one for you, /mcp for Claude and /sync for the Shortcut, all leading through a Cloudflare Tunnel to your server, while anyone else is turned away at Cloudflare.](pictures/who-gets-in.svg)

In Cloudflare Zero Trust, make the phone's key:

1. Under Access controls, Service credentials, create a service token.
2. Set its duration so that it never expires. The default is one year, and then the phone stops syncing.
3. Copy its Client ID and Client Secret. The secret is shown only once.

Then let a service token in only where a policy says so:

> [!WARNING]
> This holds for your whole organisation, not only for this server.

1. If another of your applications lets a service token in, give its policy the action Service Auth first.
2. Under Access controls, Access settings, turn on **Strict service token authentication**.

Create three self-hosted applications:

| Application | Policy | Also |
|---|---|---|
| `health.example.com` | Allow, your own e-mail address | |
| `health.example.com/mcp` | Allow, your own e-mail address | turn on **Managed OAuth** under Advanced settings |
| `health.example.com/sync` | Service Auth, that one service token and nothing else | |

Note the Application Audience (AUD) tag of each, and your team's host, such as `example.cloudflareaccess.com`.

Then keep your data out of Cloudflare's cache:

1. Add a cache rule for the zone that bypasses the cache for this host.
2. Leave Always Online off.

## 2. Fill in the settings

On the server, make a folder and copy [`docker-compose.example.yml`](../deploy/docker-compose.example.yml) into it as
`docker-compose.yml`. Fill in:

| Setting | Value |
|---|---|
| `HEALTH_SITE` | `https://health.example.com`, in lower case, nothing after the host |
| `HEALTH_ACCESS_TEAM` | your team's host |
| `HEALTH_AUDIENCE_SITE` | the audience tag of `health.example.com` |
| `HEALTH_AUDIENCE_MCP` | the audience tag of `/mcp` |
| `HEALTH_AUDIENCE_SYNC` | the audience tag of `/sync` |
| `HEALTH_OWNER` | the e-mail address you sign in with; several with commas between |
| `HEALTH_TIME_ZONE` | your home time zone, a name such as `Europe/London` |

## 3. Add the two secrets

Beside `docker-compose.yml`, make a folder `secrets` with two files.

`phone-key` holds the Client ID and the Client Secret, on one line with a space between:

```
<Client ID> <Client Secret>
```

`person.json` holds the name and date of birth that go into a blood test file:

```json
{"given": "Alex", "family": "Sample", "birth_date": "1990-01-31"}
```

Let only the server's own user, 65532, read them:

```
sudo chown 65532 secrets/phone-key secrets/person.json
sudo chmod 400 secrets/phone-key secrets/person.json
```

## 4. Start the server

```
docker compose up -d
docker compose logs health-mcp
```

> [!WARNING]
> Keep `/data` on a Docker volume, as the example does. In a folder shared from a Mac by Docker Desktop, the database
> lost pages during a large import.

The log names each setting that is missing or wrong. A wrong `phone-key` shows there once you open the set-up page, and
a wrong `person.json` once you open a blood test link.

The server speaks plain HTTP on `127.0.0.1:8080`. Once the three applications exist, and not before, publish the host
name through a Cloudflare Tunnel to that address.

<details>
<summary>With a proxy of your own</summary>

- It must accept bodies of 25 MB, and not write them to disk.
- It should not log the paths under `/labs/`: they are the blood test links.

</details>

The server itself must be able to reach your team's host, which holds the keys it checks each sign-in with.

## 5. Sign the Shortcut

iOS takes only a signed Shortcut. On the Mac:

```
git clone https://github.com/rossetv/health-mcp
cd health-mcp
go run ./cmd/make-shortcut -o unsigned.shortcut
shortcuts sign --mode anyone --input unsigned.shortcut --output health.shortcut
```

Neither file holds an address or a key. Keep `unsigned.shortcut`: an [update](running.md#update) compares with it.

Copy `health.shortcut` to the server's folder, then put it in the data folder there:

```
chmod 644 health.shortcut
docker compose cp health.shortcut health-mcp:/data/health.shortcut
```

## 6. Set up the iPhone

On the iPhone, open `https://health.example.com` in Safari and sign in. The page takes you through the rest in about 15
minutes, connecting Claude included.

Syncs start when you open or close the Health app or Claude Duet, which is Anthropic's and in the App Store. The page
also shows how to choose the Claude app instead.

The page's first step is optional: send an export of your Health history. Only an export brings
[the years before today](data.md#how-far-back-it-goes).

Next: [keep it running](running.md).
