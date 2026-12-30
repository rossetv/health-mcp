# health-mcp

Claude on your iPhone reads your Apple Health and adds to it, through a small server you run and an iPhone
Shortcut. It needs no Apple developer account.

```mermaid
flowchart LR
    C[Claude on your iPhone] <-->|you ask and add| S[Your server]
    S <-->|new data up, entries down| P[iPhone Shortcut]
    P <-->|reads and adds| H[Apple Health]
    S -.->|"blood test link: you open the file and add it"| H
```

## What you can say

| You say | What happens |
|---|---|
| "How did I sleep this week?" | Claude answers from the server's copy and says how fresh it is |
| "Log 82.4 kg" | The weight waits on the server and goes into Health at the next sync |
| "I had two eggs and toast" | Claude estimates the nutrition and queues that |
| "I slept from 11 to 7 last night" | The night waits as Asleep, or in the stages you give |
| "Cancel that" | An entry the phone has not collected yet is dropped |
| (you send a blood test) | Claude reads and saves it, lists each value and gives a link to add it to Health |
| "That ferritin is 88, not 880" | Claude corrects the saved test, or removes it, and the old link stops working |
| "Yes, that weight is in Health" | Claude records it: it names any entry Health refused or that may not have arrived |
| "How has my ferritin changed?" | Claude compares every blood test you have sent it |

The iPhone syncs when the Claude Duet or Health app opens or closes, and every two hours from 08:00 to 22:00. You switch
these on once and can change them in Shortcuts. A blood test link works for one hour: ask Claude for a new one.

## Try it

With Go installed, this runs the server with a pretend sign-in and made-up health data:

```
git clone https://github.com/rossetv/health-mcp
cd health-mcp
go run ./cmd/dev
```

The terminal prints the addresses. http://127.0.0.1:8080 is the set-up page, with no Shortcut to get; the made-up data
is behind `/mcp` and the blood test link.

## To run it for real

You need an iPhone with iOS 27 set to English, a server with Docker, a domain on Cloudflare and a Mac to sign the
Shortcut. [Install](docs/install.md) has the steps.

It copies activity, heart, sleep, body, vitals and nutrition data, but not all that Health holds:
[what is copied and how it is counted](docs/data.md).

## What it cannot do

Syncing:

- Sync while the iPhone is locked. The Shortcuts app cannot run in the background as an app can, and Health cannot
  be read then, so a sync at a fixed time often has to wait for the next one. Data is as fresh as the last sync, and
  after a long gap it catches up over several syncs, about three days of heart rate at a time.
- Find out by itself what your Health holds. A sync reads steps, and another kind only once you have named it to Claude,
  Claude has added an entry of it, or it was in the one Health export you can send at the set-up.
- Pick up everything that reaches Health days late, or is changed or deleted there later.
  [How far back it looks](docs/data.md#late-readings-and-changes).
- Warn you when a sync that runs by itself cannot reach your server. Only one you start by hand says "Could not connect
  to the server".

Blood tests:

- Put one into Health by itself, or tell whether you did. You download the file, open it and tap Add to Health.
- Show values on Health's "Add to Health" sheet: it names the tests only. Check them in Claude's list, where a misread
  number can be caught.
- Delete one value in Health: a test added this way is deleted whole. Health's Longevity and Health Age count it only if
  the iPhone's region was set to US when it was added. Both are the claims of one website, labcard.io.

Not offered:

- Change or delete entries already in Health.
- Read or add workouts.
- Add exercise minutes, stand minutes or walking heart rate. Claude can add the other kinds it copies.
- Give a diagnosis.

Not yet known:

- The blood test file has been tried on the iOS 27.3 simulator only, not on a real iPhone.
- Not yet tried on a real iPhone either: how fast the Shortcut is, blood pressure, nutrients, and adding entries while
  the phone is locked.
- Whether Claude Duet can use this connector.

[Security](SECURITY.md) says who can see your data. [Contributing](CONTRIBUTING.md) is for changing the code.
