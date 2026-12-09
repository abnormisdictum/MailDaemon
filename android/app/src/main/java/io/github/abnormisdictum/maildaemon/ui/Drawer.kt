package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowRight
import androidx.compose.material.icons.automirrored.outlined.Logout
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.outlined.AllInbox
import androidx.compose.material.icons.outlined.Archive
import androidx.compose.material.icons.outlined.AutoAwesome
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Drafts
import androidx.compose.material.icons.outlined.ErrorOutline
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Inbox
import androidx.compose.material.icons.outlined.LocalOffer
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.Report
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.outlined.Sync
import androidx.compose.material.icons.outlined.Tune
import androidx.compose.material.icons.automirrored.outlined.Send
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalDrawerSheet
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.MailAccount
import io.github.abnormisdictum.maildaemon.data.Mailbox

private sealed interface FolderAsk {
    data class Create(val account: MailAccount, val parent: Mailbox?) : FolderAsk
    data class Rename(val box: Mailbox) : FolderAsk
    data class Delete(val box: Mailbox) : FolderAsk
}

private fun icon(role: String): ImageVector = when (role) {
    "inbox" -> Icons.Outlined.Inbox
    "sent" -> Icons.AutoMirrored.Outlined.Send
    "drafts" -> Icons.Outlined.Drafts
    "archive" -> Icons.Outlined.Archive
    "junk" -> Icons.Outlined.Report
    "trash" -> Icons.Outlined.Delete
    else -> Icons.Outlined.Folder
}

/** Accounts with their folders, tags, and the other screens. */
@Composable
fun FolderDrawer(m: AppModel, mail: MailModel, close: () -> Unit) {
    var ask by remember { mutableStateOf<FolderAsk?>(null) }
    // Collapsed accounts and tags, as in the web app; remembered on the phone.
    var collapsed by remember { mutableStateOf(m.store.collapsedAccounts) }
    var tagsCollapsed by remember { mutableStateOf(m.store.tagsCollapsed) }
    fun toggle(id: String) {
        collapsed = if (id in collapsed) collapsed - id else collapsed + id
        m.store.collapsedAccounts = collapsed
    }
    fun go(p: Place) {
        mail.open(p)
        close()
    }
    fun screen(s: Screen) {
        close()
        m.navigate(s)
    }
    ModalDrawerSheet {
        LazyColumn(Modifier.padding(horizontal = 12.dp)) {
            item {
                Column(Modifier.padding(16.dp)) {
                    Text("MailDaemon", style = MaterialTheme.typography.titleLarge)
                    Text(m.me.user.email, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            item { DrawerRow("All mail", Icons.Outlined.AllInbox, 0, mail.place == Place.All, 0, onClick = { go(Place.All) }) }
            for (a in mail.accounts) {
                val open = a.id !in collapsed
                val tree = mail.tree(a.id)
                item(key = "a-" + a.id) {
                    AccountHeader(
                        a, open, unread = tree.sumOf { it.first.unseen },
                        onToggle = { toggle(a.id) }, onSync = { mail.sync(a) }, onNewFolder = { ask = FolderAsk.Create(a, null) },
                    )
                }
                if (open) items(tree, key = { "b-" + it.first.id }) { (box, depth) ->
                    FolderRow(
                        box, depth,
                        selected = mail.mailboxId == box.id,
                        onClick = { go(Place.Folder(box)) },
                        onAction = { ask = it },
                        account = a,
                    )
                }
            }
            if (mail.tags.isNotEmpty()) {
                item(key = "tags") {
                    HorizontalDivider(Modifier.padding(vertical = 8.dp))
                    Row(
                        Modifier.fillMaxWidth().clip(RoundedCornerShape(28.dp))
                            .clickable { tagsCollapsed = !tagsCollapsed; m.store.tagsCollapsed = tagsCollapsed }
                            .padding(start = 4.dp, end = 16.dp, top = 8.dp, bottom = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Icon(
                            if (tagsCollapsed) Icons.AutoMirrored.Filled.KeyboardArrowRight else Icons.Filled.KeyboardArrowDown,
                            contentDescription = if (tagsCollapsed) "Show the tags" else "Hide the tags",
                        )
                        Spacer(Modifier.width(8.dp))
                        Text("Tags", style = MaterialTheme.typography.labelLarge, modifier = Modifier.weight(1f))
                        if (tagsCollapsed) Text("${mail.tags.size}", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (!tagsCollapsed) items(mail.tags, key = { "t-" + it.tag }) { t ->
                    DrawerRow(t.tag, Icons.Outlined.LocalOffer, 0, (mail.place as? Place.Tag)?.tag == t.tag, t.count, onClick = { go(Place.Tag(t.tag)) })
                }
            }
            item {
                HorizontalDivider(Modifier.padding(vertical = 8.dp))
                if (m.ai.available) {
                    DrawerRow("Ask AI", Icons.Outlined.AutoAwesome, 0, false, 0, onClick = { screen(Screen.Ask(mail.accountId, mail.mailboxId)) })
                }
                DrawerRow("Rules", Icons.Outlined.Tune, 0, false, 0, onClick = { screen(Screen.Rules) })
                DrawerRow("Settings", Icons.Outlined.Settings, 0, false, 0, onClick = { screen(Screen.Settings) })
                DrawerRow("Sign out", Icons.AutoMirrored.Outlined.Logout, 0, false, 0, onClick = { close(); m.signOut() })
                Spacer(Modifier.padding(16.dp))
            }
        }
    }

    when (val a = ask) {
        is FolderAsk.Create -> TextDialog(
            if (a.parent == null) "New folder in ${a.account.name.ifBlank { a.account.email }}" else "New folder in ${a.parent.label}",
            "Folder name", confirm = "Create", onDismiss = { ask = null },
        ) {
            ask = null
            mail.createFolder(a.account.id, a.parent?.id.orEmpty(), it)
        }
        is FolderAsk.Rename -> TextDialog("Rename folder", "Name", initial = a.box.label, confirm = "Rename", onDismiss = { ask = null }) {
            ask = null
            mail.renameFolder(a.box, it)
        }
        is FolderAsk.Delete -> ConfirmDialog(
            "Delete “${a.box.label}”?",
            if (a.box.local) {
                "The folder and its ${a.box.total} messages are deleted from MailDaemon. This cannot be undone."
            } else {
                "The folder and its ${a.box.total} messages are deleted here and on the mail server. This cannot be undone."
            },
            "Delete",
            onDismiss = { ask = null },
        ) {
            ask = null
            mail.deleteFolder(a.box)
        }
        null -> {}
    }
}

@Composable
private fun AccountHeader(a: MailAccount, open: Boolean, unread: Int, onToggle: () -> Unit, onSync: () -> Unit, onNewFolder: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val problem = a.lastSyncError.ifBlank {
        if (a.pendingChanges > 0 && a.pendingChangesError.isNotBlank()) "${a.pendingChanges} change(s) waiting: ${a.pendingChangesError}" else ""
    }
    Column {
        HorizontalDivider(Modifier.padding(vertical = 8.dp))
        Row(verticalAlignment = Alignment.CenterVertically) {
            Row(
                Modifier.weight(1f).clip(RoundedCornerShape(28.dp)).clickable(onClick = onToggle).padding(start = 4.dp, top = 4.dp, bottom = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Icon(
                    if (open) Icons.Filled.KeyboardArrowDown else Icons.AutoMirrored.Filled.KeyboardArrowRight,
                    contentDescription = if (open) "Hide the folders of ${a.name.ifBlank { a.email }}" else "Show the folders of ${a.name.ifBlank { a.email }}",
                )
                Spacer(Modifier.width(8.dp))
                Column(Modifier.weight(1f)) {
                    Text(a.name.ifBlank { a.email }, style = MaterialTheme.typography.labelLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    if (a.name.isNotBlank()) Text(a.email, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
                }
                if (!open && unread > 0) Text("$unread", style = MaterialTheme.typography.labelMedium, modifier = Modifier.padding(horizontal = 4.dp))
            }
            IconButton(onClick = onSync) { Icon(Icons.Outlined.Sync, contentDescription = "Check for new mail") }
            Box {
                IconButton(onClick = { menu = true }) { Icon(Icons.Outlined.MoreVert, contentDescription = "Account actions") }
                DropdownMenu(menu, { menu = false }) {
                    DropdownMenuItem(text = { Text("New folder") }, onClick = { menu = false; onNewFolder() })
                }
            }
        }
        if (problem.isNotBlank()) {
            Row(Modifier.padding(start = 16.dp, end = 8.dp, bottom = 4.dp), verticalAlignment = Alignment.Top) {
                Icon(Icons.Outlined.ErrorOutline, null, Modifier.size(16.dp), tint = MaterialTheme.colorScheme.error)
                Spacer(Modifier.width(4.dp))
                Text(problem, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error, maxLines = 3, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun FolderRow(box: Mailbox, depth: Int, selected: Boolean, onClick: () -> Unit, onAction: (FolderAsk) -> Unit, account: MailAccount) {
    var menu by remember { mutableStateOf(false) }
    Box {
        DrawerRow(box.label, icon(box.role), depth, selected, box.unseen, onClick = onClick, onLongClick = { menu = true })
        DropdownMenu(menu, { menu = false }) {
            DropdownMenuItem(text = { Text("New subfolder") }, onClick = { menu = false; onAction(FolderAsk.Create(account, box)) })
            if (box.role.isEmpty()) {
                DropdownMenuItem(text = { Text("Rename") }, onClick = { menu = false; onAction(FolderAsk.Rename(box)) })
                DropdownMenuItem(text = { Text("Delete") }, onClick = { menu = false; onAction(FolderAsk.Delete(box)) })
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun DrawerRow(
    label: String,
    icon: ImageVector,
    depth: Int,
    selected: Boolean,
    badge: Int,
    onClick: () -> Unit,
    onLongClick: (() -> Unit)? = null,
) {
    val bg = if (selected) MaterialTheme.colorScheme.secondaryContainer else Color.Transparent
    Row(
        Modifier.fillMaxWidth().clip(RoundedCornerShape(28.dp)).background(bg)
            .combinedClickable(onClick = onClick, onLongClick = onLongClick)
            .padding(start = (16 + depth * 16).dp, end = 16.dp, top = 12.dp, bottom = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(icon, contentDescription = null, modifier = Modifier.size(22.dp))
        Spacer(Modifier.width(12.dp))
        Text(
            label,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            fontWeight = if (badge > 0) FontWeight.SemiBold else FontWeight.Normal,
            modifier = Modifier.weight(1f),
        )
        if (badge > 0) Text("$badge", style = MaterialTheme.typography.labelMedium)
    }
}
