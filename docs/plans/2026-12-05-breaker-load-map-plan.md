---
status: planned
last_modified: 2026-12-05
summary: "Map every Home Assistant-controllable load to its Leviton smart breaker by toggling loads and watching per-breaker power, never touching a breaker"
---

# Plan: map loads to breakers with a closed loop

## Decision

George, 2026-12-05: "I've realized that we probably have all the pieces to perform a closed
loop analysis of the lutron outlets. Since you have the casetta switch access and lutro acces
via home assistant - you can test them all. The one exception is position 21 which I know is
the data closet - we absolutely don't want to mess w/ that and teh load should be obvious.
Design a plan to test all the known knobs/levers and figure out which devices are on which
breakers"

(Recorded by the /desk orchestrator.) The per-breaker meters are **Leviton LDATA** smart
breakers (integration `ldata`); the lights and switches are **Lutron Caséta**
(`lutron_caseta`). "Lutron outlets" above means the Leviton breakers.

## What Home Assistant has (surveyed 2026-12-05)

**Panel:** one Leviton LWHEM hub (`LDATA`, fw 2.0.13), 23 smart breakers. Each breaker exposes
`sensor.*_watts`, `sensor.*_amps`, `binary_sensor.*_status` (attributes: `position`, `model`,
`rating`, `poles`, `leg`, `canRemoteOn`) and **`switch.*_breaker`, a remote trip/close
switch**. Every breaker reports `canRemoteOn: true`.

| Positions | Breakers |
|---|---|
| 1–8, 10, 12, 14, 16–18, 20, 22–24, 26 | single-pole, 15 A or 20 A, AFCI/GFCI |
| 11 | 2-pole 30 A GFCI (240 V) |
| 9, 13, 15 | not in the integration (empty, or ordinary breakers; check the panel) |
| **19** | named "Refridgerator" in the Leviton app; reports **off, 0 W** |
| **21** | **data closet (George). Reports off, 0 W.** |
| **25** | reports **off, 0 W** |

Positions 19, 21 and 25 read `off` with 0 W although the fridge and the data closet are
obviously powered, so **those three breakers appear not to be reporting** (unconfirmed; see
open question 4). The data closet cannot be
seen by this method at all, and it is excluded from it anyway.

**Levers (loads HA can switch):**
- **Caséta:** 28 lights (many dimmers) and 6 switches (closets, chandelier, three exhaust
  fans), roughly one per fixture in every room and outside. The main levers.
- **Wolf oven:** two oven lights (`switch.30_double_wall_oven_*light`). Ovens heating are a
  lever too, but see the open questions.
- **Thermostats:** Entry and Hall Landing (heat only). Calling for heat starts the
  heating equipment's blower or pump, which identifies the HVAC circuit.
- **Jasco outlet** `switch.dining_room_outlet` (has its own power sensor).
- **Audio nodes:** play versus idle on kitchen, living-room and office. The change is small.

**Not levers. These are never actuated:** every `switch.*_breaker`, the Sub-Zero fridge and
freezer, the dishwasher, the espresso machine, the data closet and anything in it, and the
Z2M permit-join.

## The instrument problem: check it first

The per-breaker sensors change rarely. Over 24 h, position 23 changed 12 times and position 11
changed once, with steps of hundreds of watts. `sensor.home_watts` updates every 60 s. So
either LDATA pushes a breaker only on a large change, or the integration polls breakers
slowly. A 10 W LED fixture may never show up. Find out before designing the toggle timing,
and don't fit the experiment to an instrument that can't see the signal.

(Recorded by the /desk orchestrator.) `sensor.home_watts` is not a whole-house reference. At
the 2026-12-05 survey it read 223 W, exactly the sum of the four non-zero breakers
(16 + 49 + 79 + 79), so it appears to total the reporting smart breakers only. The data
closet and any ordinary breakers are outside it.

## Phases

**Phase 0 — measure the instrument (read-only).**
1. Read the `ldata` integration's options for its update interval and live-data mode, and
   whether `sensor.*_watts` comes from polling or the websocket.
2. From recorder history, measure each breaker's update cadence and smallest observed step.
3. One active check, with George's OK: switch on a big known load (both oven lights, or a
   room's worth of Caséta lights at 100%) for 5 minutes and see which breaker moves, how
   fast, and by how much. This sets the detection floor (smallest watts reliably seen) and
   the dwell time per step.
4. If the floor is too coarse for single fixtures, raise the update rate (integration option)
   or test **groups** of fixtures (whole room on at 100%), then split groups only where needed.

**Phase 1 — mine history (no actuation).** Every Caséta, oven-light and thermostat change in
the recorder is an experiment that already ran. For each change, compare each breaker's
reading before and after (aligned to the measured cadence). Many repeated events give a
likely breaker per load, with a confidence. Loads that come out unambiguous are done.

**Phase 2 — active tests for the rest.** One lever at a time, house otherwise quiet:
- Snapshot every lever's state first (`scene.create` with `snapshot_entities`) and restore it
  after each test and at the end, including on error or abort.
- Pattern per lever: off (baseline), on at 100%, off, on, off. Each step lasts the dwell time
  from phase 0. Two on-cycles separate a real response from a coincidence such as the fridge
  compressor or a dishwasher cycle.
- Attribute a lever to the breaker whose change follows the pattern in both cycles, above the
  detection floor. Otherwise mark it **unresolved**. No guesses.
- The script **allowlists** the levers it may call and refuses every other entity and service.
  No `switch.*_breaker`, no `ldata` services, and nothing on position 21.
- **Confounders.** Automations (the thermostat schedules, any lighting automations) and
  people can change a lever or another load mid-test. Record every state change on every
  lever during the window, and use the change's `context` to tell the script's own calls from
  anything else. Discard and rerun a window that saw an outside change. Keep the thermostat
  schedules from firing inside a window: schedule around them, or turn them off with
  George's OK and back on afterwards.

**Phase 3 — record the map.** A table of position → breaker → loads → confidence (history,
active, or unresolved), plus breakers with no lever found (receptacle-only circuits, which
need a plug-in load or a person to check). Then decide where the names live: renaming
breakers in the Leviton app is what makes the HA names readable.

## Where the result is kept

The map is a household detail, and this repo is public. Keep it out of the repo by default,
in Home Assistant (breaker names) and George's private notes. Only the method lives here.

## Open questions for George (one at a time)

1. **When can the active tests run?** Bedroom and nursery lights get switched. Recommend a
   daytime window with those rooms empty, George nearby.
2. Can the ovens be heated briefly as a lever (identifies the 240 V circuit), or lights only?
3. Should the thermostats' call for heat be used as a lever?
4. Positions 19 and 25 report off and 0 W. Check them in the Leviton app, or leave them as
   "not reporting" in the map?
