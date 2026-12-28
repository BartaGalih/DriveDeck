# DriveDeck design

A compact, neutral file manager. White panels, thin borders, black primary actions. Color is used only for meaning, so the files stand out. PRD.md decides features; this file decides how they look.

Stack: Tailwind CSS, shadcn/ui, lucide icons, Inter (fallback: system-ui, sans-serif). Light theme only in version 1.

## Colors

| Token | Value | Use |
|---|---|---|
| surface | #FFFFFF | Sidebar, cards, table, dialogs |
| background | #F7F7F7 | Main content area |
| muted | #F1F1F1 | Hover, active nav item, tab track |
| border | #E5E5E5 | 1px borders and dividers |
| text | #171717 | Text, primary buttons, progress fill |
| text-secondary | #6B6B6B | Metadata, labels, icons |
| focus | #2563EB | Focus ring, selection, drop targets |
| focus-tint | #EFF6FF | Selected row and drop target fill |
| danger | #B3261E | Errors and trash actions |

File type icon colors: PDF red, Sheets green, Docs blue, Slides amber, folders and others gray.

## Type and spacing

| Role | Size / line | Weight |
|---|---|---|
| Page title | 20 / 28 | 600 |
| Section title | 14 / 20 | 600 |
| Body and table | 14 / 20 | 400 |
| Metadata | 12 / 16 | 400 |

- Spacing on a 4px grid: 4, 8, 12, 16, 24.
- Radius: 12px cards and panels, 8px buttons and inputs, 4px checkboxes.
- Shadows only on dialogs, menus, toasts and the transfer tray.

## Layout

```
+-----------+------------------------------------------+
| DriveDeck | Breadcrumbs                  Search      |
|           +------------------------------------------+
| All files | Title                 [Upload] [New folder] |
| Accounts  | Folders                                      |
|  account  | [Folder tile] [Folder tile] [Folder tile]    |
|  account  | Files                                        |
|  account  | [ ] Name   Account   Modified   Size  ..     |
| + Add     | [ ] ...                                  |
| Trash     |                                          |
+-----------+------------------------------------------+
```

- Sidebar: 240px. Top bar: 56px. Main content: full width, 24px padding.
- Sidebar and top bar stay visible while scrolling. The desktop sidebar can collapse to an icon rail; on narrow screens it becomes a drawer.
- Right panel (360px) appears only for file details and preview. Double-click or Enter opens a large preview dialog.
- Below 1024px the right panel becomes a full-screen dialog. Below 768px the sidebar becomes a drawer, and the table shows name, modified and actions.

## Components

**Sidebar account:** email (truncated), thin storage bar, "8.2 GB of 15 GB used". Show "Reconnect" in danger color with an icon when the token fails.

**Folder card:** folder icon, name, item count if known, account, actions menu. Render folders in a separate section above the file table as a wrapping tile grid.

**File table:** checkbox, name with type icon, account, modified, size, actions menu. 44px rows, sortable headers, muted hover. Show "—" for unknown sizes.

**Selection bar:** replaces the type tabs when items are selected. Shows the count, Download, Copy to, Move to, Move to trash.

**Buttons:** primary is black with white text. Secondary is white with a border. Destructive uses danger.

**Upload:** open a dialog to choose the destination account and files; show the target folder. Place the New folder action beside Upload.

**Copy/Move dialog:** file name, source, destination account with free space, warning that links, sharing, comments and history may not carry over.

**Transfer tray:** bottom right, collapsible. Each job shows name, route, status, progress bar (indeterminate if unknown) and Retry on failure.

**Toast:** bottom center. Trash actions include Undo.

## Drag and drop

- Dragged items: a small preview with name and count.
- Valid target: focus border and focus-tint fill.
- Invalid target: not-allowed cursor.
- Files from the computer: dashed overlay naming the destination.
- The Trash nav item turns danger color when something is dragged over it.
- Every drag action is also in the actions menu.

## States and copy

- Empty, no accounts: "Connect a Google account to see your files." [Add account]
- Empty folder: "This folder is empty. Drop files here to upload."
- No search results: "No files match your search."
- Loading: skeleton rows.
- Error: say what failed and offer Retry.
- Use sentence case and the same verb everywhere, for example "Move to trash".

## Accessibility

- Keyboard access for all actions, with a visible focus ring.
- Never rely on color alone.
- Icon-only buttons have labels and tooltips.
- Respect reduced motion.

## Do not include

Upgrade prompts, notifications, analytics, recent files, or placeholder people and company names.
