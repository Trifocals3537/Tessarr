# Tessarr interface

Tessarr is a media gateway. A person opening it should be able to find a transfer, see which source is serving it, and tell whether a file needs attention.

## Navigation

Use the shared Go layout for application pages. Keep route names stable, prefix internal links with `.URLBase` and use the same navigation markup at every width.

- **Queue** is home. **Browse** shows library contents. **Repair** holds checks and recovery.
- **Activity** opens `/stats`. Keep Logs accessible from Activity and the resource links.
- **Settings** holds configuration. **Add download** is the primary header action and opens `/download`.
- Identify the current page with `aria-current="page"`, a marker and an accent. Keep sign-in and registration separate from application navigation.
- At desktop widths, use a labeled ink sidebar. At 701–960 px, stack each label below its icon. At 700 px and below, use a top bar and five labeled links. Keep the content in the document scroll area.

## Visual language

Keep the original mosaic mark on a light tile. Use its geometry sparingly at the base of the sidebar. Let thin dividers and changes in surface color separate content. Reserve elevation for overlapping controls.

| Role | Light | Dark | CSS variable |
| --- | --- | --- | --- |
| Canvas | #f8f6f0 | #0d1424 | `--color-base-200` |
| Surface | #fffefa | #131c2e | `--color-base-100` |
| Primary text | #172239 | #eff0ee | `--color-base-content` |
| Secondary text | #606977 | #a9b5c8 | `--app-muted` |
| Action | #116f6b | #68cec0 | `--color-primary` |
| Divider | #e3e2dc | #29354a | `--app-line` |
| Sidebar | #111d34 | #0b1120 | `--app-rail` |

Use the theme tokens in `pkg/server/assets/styles.css`. Keep violet as a secondary accent. Follow the system appearance until the user chooses a theme. Keep icons, typography and styles local to the installation.

- Use Inter when available, with system sans-serif fallbacks. Set the page heading at 26 px, 22 px on small screens. Use 14 px for names, 13 px for controls and 12 px for metadata.
- Use tabular numbers for changing values and monospace for identifiers, versions and transfer figures. Allow long filenames and provider names to wrap.
- Start with a 4 px spacing unit, 8–12 px between controls and 16–24 px between regions. Use 7 px control corners and 10 px surface corners.
- Use `.app-heading`, `.app-actions` and `.app-button` from `assets/css/shell.css`. Give the primary action `.app-primary`. Keep icons supplemental to text. Use native links, buttons, inputs and dialogs.

## Queue behavior

Organize rows around **Name**, **Source**, **State** and **Transfer**. Nest category and size under the name. Show the active provider with its protocol. Keep identifiers, seed counts and secondary actions in details. On phones, stack the same information in two rows and group the filters.

- Progress measures completion. Use teal for active work, amber for stalls and red for actual errors. Always include a label and an icon.
- Transfer completion and the last library check are independent. Show a check only when its identity is verified. Give an absent or outdated check an explicit unknown or stale state. Never imply guaranteed playback.
- Keep refreshes quiet. Preserve focus, expanded details and selection for entries still on the page. Distinguish first load, an empty queue, no matches and stale data.
- Show exactly which entries a bulk action affects. Spell out the effect on local outputs, the library and provider copies before removal. Keep destructive actions separate from inspection.

## Add download and Browse

Use the shared patterns in `assets/css/workflows.css` for source switches, form fields, related actions, status labels and dialogs.

- Keep the Torrent and Usenet drafts together. Show the count for each source and the combined batch before submission. Use the limits from the import handler. Keep provider settings specific to torrents and show any category override.
- Make partial success recoverable. Keep only failed inputs after a complete, ordered response. If the outcome is uncertain, preserve the draft and direct the operator to check the queue.
- Start Browse at All entries. The Library breadcrumb opens provider, protocol and custom folders. Preserve path, sorting, search and page in browser history. Clear selection on navigation.
- Label whole-entry checks separately from individual file failures. A recheck targets the entry. Only show a file failure that matches the stored ownership and file evidence. Never infer health from a directory name.
- Keep routine downloads one click away. Require a named review before deleting library entries and explain the effect on provider copies.

## Repair

Open **Needs attention** first. Expand the linked entry or the most recent failure. Pair the filename and recorded reason with the last check time and any relevant Arr identifiers. Keep stale results visibly separate from current failures.

- Queue and Browse use a URL fragment with the verified entry name to open the matching check. A missing or changed result must be explained. Opening a link never initiates repair work.
- Manual checks default to detection only. Let the user choose the library or one movie or series. Keep replacement an explicit opt-in and explain that Arr may delete files before finding a replacement.
- Review the named entries and linked files before requesting replacement. Recheck the stored evidence at confirmation and never send an empty replacement list. Acknowledgement of a run or recheck is distinct from its result.
- Keep **Run history**, **PAR2 recovery** and **Cleanup** separate. Confirm the chosen recovery target and NZB. Preserve workflow identity and revision when resolving cleanup. Distinguish clearing saved checks from clearing history or removing files.

## Activity

Open **Streams** first. Keep **Providers**, **Mount**, **System** and **Logs** directly linkable. Show shared library totals once. Label the time of the last successful fetch and keep the last response visible on refresh errors.

- Keep provider speed tests and mount maintenance manual. Confirm cache cleanup and purge separately.
- Read logs only on demand. Search the displayed excerpt locally, render it as text and link to the complete log.

## Settings and setup

Group settings by application, connections and library. Keep the current section in the URL. Mark unsaved sections and edited controls, and keep the save decision visible while scrolling.

- Compare the form against its loaded state. Preview only the resulting merge patch using the server's restart rules. Disable saving until the latest draft is checked. Apply live changes with a restart guard and confirm disruptive changes explicitly.
- Keep account credentials separate from the settings patch. Browsing a mount backend must leave the selected backend alone.
- Guide setup through access, debrid, Usenet, downloads and mounting. Offer sign-in skipping only for a loopback listener. Let users edit individual steps from the final review and clearly identify the restart. Never display passwords or API keys in the review.

## Verification

Check keyboard navigation, visible focus, reduced motion, both themes and widths down to 320 px. Include long names, mixed sources, slow responses, empty results and a non-root URL base. Use synthetic entries. Rebuild the checked-in assets with `npm run build`, run `npm test` and test the affected Go package before shipping.
