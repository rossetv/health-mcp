# Keep it running

Run the `docker compose` commands on the server, in the folder that holds `docker-compose.yml`.

## Update

[Back up](#back-up) first: a new version can change the database so that an older one no longer opens it. Then update
the server:

```
docker compose pull
docker compose up -d
```

Then see whether the Shortcut changed too. On the Mac, in `health-mcp`:

```
git pull
go run ./cmd/make-shortcut -o new.shortcut
cmp unsigned.shortcut new.shortcut
```

If `cmp` prints nothing, you are done. If it reports a difference:

1. Rename `new.shortcut` to `unsigned.shortcut`.
2. Sign it and copy it to the server, from the `shortcuts sign` command of
   [step 5](install.md#5-sign-the-shortcut) on.
3. On the iPhone, delete Health Sync in Shortcuts, and its file in Downloads.
4. Open the set-up page and follow steps 2 to 4.

## Back up

The backup holds the database, the key that signs blood test files and the Shortcut. The server stops meanwhile, so that
the database is not copied halfway through a write.

```
docker compose stop health-mcp
docker run --rm --volumes-from "$(docker compose ps -aq health-mcp)" -v "$PWD":/out alpine \
  tar czf /out/health-backup.tar.gz -C /data --exclude=./import .
docker compose start health-mcp
```

The archive is your health data, not encrypted: keep it as safe as the server. Keep a copy of `secrets` too.

## Restore

> [!WARNING]
> This replaces everything the server holds now.

With `health-backup.tar.gz` in the same folder:

```
docker compose stop health-mcp
docker run --rm --volumes-from "$(docker compose ps -aq health-mcp)" -v "$PWD":/out alpine \
  sh -c 'cd /out && tar tzf health-backup.tar.gz >/dev/null &&
    rm -rf /data/* && tar xzf health-backup.tar.gz -C /data'
docker compose start health-mcp
```

If the archive is missing or damaged, nothing is deleted.

## Revoke the phone's key

Do this if the phone is lost, or if someone else got the Shortcut or the set-up code. In Cloudflare Zero Trust:

1. Under Access controls, Service credentials, Service Tokens, open the token's three dots.
2. Choose **Rotate secret**, then *Revoke immediately*, then **Rotate**.
3. Copy the new Client Secret. It is shown only once.

The old key stops working within seconds. Claude still answers from the copy, but nothing syncs until you put the new
key in place. On the server, in the same folder, run:

```
sudo tee secrets/phone-key >/dev/null
```

Type the Client ID, which has not changed, a space and the new Client Secret. Press Enter, then Ctrl+D.

Then, on the same iPhone:

1. Copy the set-up code from the set-up page.
2. In Shortcuts, tap **Edit** on Health Sync.
3. Paste the code over the old one in the first box, **Text**.

On a new iPhone, follow the set-up page from the start instead.

If the iPhone is lost or stolen, its Safari and its Claude app may still be signed in as you:

- In Cloudflare Zero Trust, go to **Team & Resources** > **Users**, tick your user, then choose **Action** > **Revoke**.
  Safari can sign in again while the phone can still get into your e-mail or whatever else you sign in with, so end its
  access there too.
- In a web browser on [claude.ai](https://claude.ai), click your initials, then **Settings** > **Account** >
  **Log out of all devices**.

## Turn kinds off

Add `HEALTH_OFF` to the `environment` in `docker-compose.yml`. `read:` stops syncs reading a kind, and `log:` stops
Claude adding it:

```yaml
HEALTH_OFF: read:heart_rate log:water
```

Then run `docker compose up -d`. What was already copied stays, and Claude can still answer from it. The names are in
[`kinds.go`](../internal/kinds/kinds.go), and `blood_pressure` stands for both its values.

## When it does not sync

Ask Claude how fresh your data is. It says when the last sync was, what is missing and why. Then:

1. Unlock the iPhone and look for an alert from Shortcuts. Until you answer it, no other sync runs.
2. In Shortcuts, play Health Sync by hand. Only then does it say "Could not connect to the server" if it cannot reach
   it: a sync that starts by itself does not tell you.
3. In Cloudflare, check that the phone's service token has not expired.
4. On the server, read `docker compose logs health-mcp`.

If syncs run but bring nothing, check that Shortcuts may read your data: on the iPhone, in Settings, Privacy &
Security, Health, Shortcuts.

If you see two Shortcuts, Health Sync and Health Sync 2, an old file was still in Downloads. Delete both Shortcuts and
both files, then follow steps 2 to 4 of the set-up page.

After a long gap the copy catches up over several syncs, about three days of heart rate in each.
