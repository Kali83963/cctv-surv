# Filling in the camera locations

Campus Vision needs to know where each camera is and which way it points. With that, the map shows each camera and what it can see, and the people counts from its footage land in the right place.

Open `cameras-template.csv` in Excel or Google Sheets. There is one row per camera whose recordings we have. Fill in the empty columns, then save it as **CSV UTF-8 (comma delimited)**. Do not use the semicolon option that some Excel settings offer.

Do not change `camera_id` or `footage_source`. If a camera is missing, add a row and leave `footage_source` empty.

## What to fill in

| Column | What to write | How to find it |
|---|---|---|
| `name` | A short name people recognise, such as "Main gate, inbound" | |
| `latitude`, `longitude` | The camera's position, as decimal numbers such as 24.93312 and 67.11140 | In Google Maps, long-press (phone) or right-click (computer) exactly where the camera is mounted, then copy the two numbers shown. Or stand under the camera and read your phone's GPS. |
| `indoor_outdoor` | `outdoor` or `indoor` | |
| `building`, `floor` | Leave empty | For an indoor camera, write the building, floor and room in `notes`; we fill these in. |
| `mount_height_m` | Height of the camera above the ground or floor, in metres | Measure if you can. Otherwise estimate: about 3.5 m per storey, or the pole height. |
| `heading_deg` | The compass direction the camera faces: 0 = north, 90 = east, 180 = south, 270 = west | Stand under the camera, face the same way it looks, and read a phone compass app. |
| `tilt_deg` | How far the camera looks down below horizontal, in degrees | An estimate is fine: about 15 for a camera looking far away, about 35 for one looking at the ground nearby, about 90 for one looking straight down. |
| `lens_hfov_deg` | How wide the camera's view is, in degrees | On the camera's datasheet, from the model number on its label. Leave empty if unknown. |
| `notes` | Anything that helps: the building, floor and room, "on the pole left of the gate", "faces the cafeteria entrance" | |

## Good to know

- Rough values are fine. Each camera is fine-tuned later from a frame of its own recording. These numbers only need to be close enough to put it in the right place.
- You can send the file even if some rows are still empty. Empty rows are skipped and can be filled in later.
- Please do not put camera passwords or stream addresses in this file. Those are entered separately and stored encrypted.
