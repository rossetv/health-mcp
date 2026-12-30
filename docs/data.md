# Your data

Claude counts days in your iPhone's time zone. After you travel, that holds from the next sync on, for earlier days too.
A night keeps the date and times it had where you slept it; after a flight, the first one does if the iPhone syncs
within three hours of your waking. Steps, energy and the like are kept in hours of your home zone, so where the iPhone
is half an hour or a quarter off it, a day's total can differ a little from Health's. Nights from before the first sync,
such as those an export brings, are dated in your home zone.

## The kinds

| Area | Kinds |
|---|---|
| Activity | steps, walking and running distance, cycling distance, flights climbed, active energy, resting energy, exercise minutes, stand minutes |
| Heart | heart rate, resting heart rate, walking heart rate, heart rate variability, cardio fitness |
| Sleep | sleep |
| Body | weight, height, body mass index, body fat, lean body mass, waist |
| Vitals | respiratory rate, blood oxygen, body temperature, blood pressure, blood glucose |
| Nutrition | food energy, protein, carbohydrates, fat, saturated fat, sugar, fibre, sodium, cholesterol eaten, caffeine, water |

Nothing else that Health holds is copied: no workouts, vitamins or swimming distance, for example.

Claude can add all of these except exercise minutes, stand minutes and walking heart rate.

A sync reads steps, and any other kind once the server knows that your Health holds it: from the export you sent, from
an entry Claude added, or because you told Claude. After you buy a new device, such as a first Apple Watch, tell Claude
what it measures.

## How far back it goes

The export you can send at the set-up brings all the years before. Without it, the copy starts about three days
back. For weight, sleep and the like, syncs fetch the last month too, within a week or so.

### Late readings and changes

![Syncs read about the last three days again every day, and about 30 days of weight, sleep and the like once a week, so a weight typed in five days late reaches the copy while steps a week late can stay missing.](pictures/how-far-back.svg)

Steps can come that late when the iPhone was off for a week while you wore the Watch. They can stay missing from the
copy, but Health itself has them.

Something you change or delete in Health stays as it was in the copy, if it is older than what syncs read again.

## Two devices

What the iPhone and the Watch both recorded is counted once, as in Health.

Keep "Watch" and "iPhone" in your devices' names, such as Alex's Apple Watch, so that syncs can tell them apart.

Energy can differ from what Health shows, as the iPhone gives it only as hourly sums:

- In an hour with a sum from the Watch, only that sum counts. Energy you typed in for that hour does not.
- If the iPhone gives none of the Watch's energy, the hours you wore it are left out. Claude names them, and syncs ask
  again for about three days.
- Without a Watch, when two apps write energy in the same hour, the larger sum counts.

## Blood tests

Claude reads the test you send, saves it and gives you a link. To put the test into Health:

1. Check the values in Claude's list. Health's own sheet names the tests but not their values.
2. Open the link and download the file. The link works for one hour: ask Claude for a new one at any time.
3. Open the file and tap Add to Health.

Claude cannot see whether you did.

If you correct or remove a test in Claude, Health does not change. Delete the old one there yourself, which removes the
whole test, then add the corrected one.

## Readings below zero

They are not copied. Claude says which there are, so that you can delete them in Health.
