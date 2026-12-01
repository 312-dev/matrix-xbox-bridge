# Unreleased

* Xbox friends can be listed and searched through the
  provisioning API, and a chat started with one who has never messaged you.
* The personal filtering space is named after the network only, without the
  gamertag. A space that already exists keeps its name.
* Online, away and offline status of the other players in your rooms, as Matrix
  presence with the game they are in as its status message (`presence_interval_seconds`, 0 to turn off).

# v0.2.0

First tagged release with binaries and a `ghcr.io` image.

* Bridges 1:1 and group conversations, backfill, read receipts, deletes.
* Voice messages arrive as playable audio; the transcript is used only when
  the audio download fails.
* Shared game clips and screenshots arrive as video or image while Xbox still
  hosts them, and as a short note once it does not.
* Backfill is sorted by timestamp, so history lands in order on plain Synapse.
* `max_chat_age_days` leaves conversations idle for longer than that without
  a room.
* Login via an Azure app (auth code) or, when enabled, the first-party
  device-code flow.
