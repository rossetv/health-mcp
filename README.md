# health-mcp

Ask Claude on your iPhone about your Apple Health data, and add to it by talking. It works through a small server you
run and an iPhone Shortcut, and needs no Apple developer account.

![You ask Claude how you slept and it answers from the copy on your server, which the Health Sync Shortcut filled from Apple Health; you log a weight and it waits on the server until the next sync puts it into Apple Health.](docs/pictures/how-it-works.svg)

## What you can say

![Things to say to Claude in three groups: ask about your sleep or heart rate, add a weight, a meal or a night, and send a blood test, which you check and add to Health yourself.](docs/pictures/what-you-can-say.svg)

You can also put a saved blood test right ("that ferritin is 88, not 880") or have it removed. If Health refused
something you added, or it may not have arrived, Claude tells you.

## Good to know before you install

- A sync starts when you open or close Claude, Claude Duet or Health on the iPhone, never while it is locked. The copy is
  only as fresh as the last one.
- Claude cannot change or delete what is already in Health, and it neither reads nor adds workouts.
- You add a blood test to Health yourself: download the file from Claude's link, which works for one hour, and open it.
- Reading has been tried on a real iPhone with iOS 27.3. So has adding a weight; other entries and
  blood tests have not been tried on one yet.
- It is not medical advice.

## Try it

With Go installed, this runs the server on your computer with a pretend sign-in and made-up health data:

```
git clone https://github.com/rossetv/health-mcp
cd health-mcp
go run ./cmd/dev
```

Open http://127.0.0.1:8080 to see the set-up page.

## Install

You need an iPhone with iOS 27 set to English, a server with Docker, a domain on Cloudflare, and a Mac to sign the
Shortcut. **[Install it step by step](docs/install.md).**

## More

- [Your data](docs/data.md): what is copied, how it is counted, how far back it goes
- [Keep it running](docs/running.md): update, back up, a lost phone, when it does not sync
- [Security](SECURITY.md): who can see your data, and how to report a problem
- [Contributing](CONTRIBUTING.md): build, test, send a change

GPL-3.0, see [LICENSE](LICENSE).
