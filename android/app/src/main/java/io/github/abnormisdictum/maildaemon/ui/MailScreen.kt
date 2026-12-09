package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.ExpandLess
import androidx.compose.material.icons.filled.ExpandMore
import androidx.compose.material.icons.filled.Menu
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Attachment
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.FilterList
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.LocalOffer
import androidx.compose.material.icons.outlined.LowPriority
import androidx.compose.material.icons.outlined.MarkEmailRead
import androidx.compose.material.icons.outlined.MarkEmailUnread
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.PriorityHigh
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.outlined.StarBorder
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalNavigationDrawer
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.material3.rememberDrawerState
import androidx.compose.material3.DrawerValue
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.MailAction
import io.github.abnormisdictum.maildaemon.data.MessageSummary
import io.github.abnormisdictum.maildaemon.data.Target
import io.github.abnormisdictum.maildaemon.util.Format
import kotlinx.coroutines.launch

/** The bulk actions that ask something first. */
private enum class Ask { Delete, Move, Tag, Untag, Importance }

@OptIn(ExperimentalMaterial3Api::class, ExperimentalFoundationApi::class)
@Composable
fun MailScreen(m: AppModel, mail: MailModel) {
    val drawer = rememberDrawerState(DrawerValue.Closed)
    val scope = rememberCoroutineScope()
    var asking by remember { mutableStateOf<Ask?>(null) }
    var searching by rememberSaveable { mutableStateOf(false) }

    androidx.activity.compose.BackHandler(enabled = drawer.isOpen || mail.selecting || searching) {
        when {
            drawer.isOpen -> scope.launch { drawer.close() }
            mail.selecting -> mail.clearSelection()
            else -> {
                searching = false
                mail.applyFilter(mail.filter.copy(query = ""))
            }
        }
    }

    ModalNavigationDrawer(
        drawerState = drawer,
        drawerContent = {
            FolderDrawer(m, mail) { scope.launch { drawer.close() } }
        },
    ) {
        Scaffold(
            topBar = {
                when {
                    mail.selecting -> SelectionBar(mail) { asking = it }
                    searching -> SearchBar(mail) { searching = false }
                    else -> ListBar(mail, onMenu = { scope.launch { drawer.open() } }, onSearch = { searching = true })
                }
            },
            floatingActionButton = {
                if (!mail.selecting) {
                    ExtendedFloatingActionButton(
                        onClick = { m.navigate(Screen.Compose()) },
                        icon = { Icon(Icons.Outlined.Edit, contentDescription = null) },
                        text = { Text("Write") },
                    )
                }
            },
        ) { pad ->
            PullToRefreshBox(
                isRefreshing = mail.refreshing,
                onRefresh = { mail.refresh(pull = true) },
                modifier = Modifier.padding(pad).fillMaxSize(),
            ) {
                MessageList(m, mail)
            }
        }
    }

    when (asking) {
        Ask.Delete -> DeleteDialog(mail.target().size, onDismiss = { asking = null }) { fromServer ->
            asking = null
            mail.apply(mail.target(), MailAction("delete", fromServer = fromServer))
        }
        Ask.Move -> {
            val accountIds = if (mail.allMatching) {
                setOf(mail.accountId)
            } else {
                mail.messages.filter { it.id in mail.selected }.mapTo(HashSet()) { it.accountId }
            }
            val accountId = accountIds.singleOrNull()?.takeIf { it.isNotEmpty() }
            if (accountId == null) {
                AlertDialog(
                    onDismissRequest = { asking = null },
                    title = { Text("Move") },
                    text = { Text("Messages can only be moved within one account. Select messages of one account.") },
                    confirmButton = { TextButton(onClick = { asking = null }) { Text("OK") } },
                )
            } else {
                val tree = mail.tree(accountId)
                ChoiceDialog(
                    title = "Move to",
                    options = tree.map { it.first }.filter { it.id != mail.mailboxId },
                    label = { it.label },
                    indent = { b -> tree.first { it.first.id == b.id }.second },
                    confirm = "Move",
                    onDismiss = { asking = null },
                ) {
                    asking = null
                    mail.apply(mail.target(), MailAction("move", mailboxId = it.id))
                }
            }
        }
        Ask.Tag -> TextDialog("Add tags", "Tags, separated by commas", confirm = "Add", onDismiss = { asking = null }) { text ->
            asking = null
            val tags = text.split(',').map { it.trim().lowercase() }.filter { it.isNotEmpty() }
            if (tags.isNotEmpty()) mail.apply(mail.target(), MailAction("tag", tags = tags))
        }
        Ask.Untag -> {
            val present = if (mail.allMatching) {
                mail.tags.map { it.tag }
            } else {
                mail.messages.filter { it.id in mail.selected }.flatMap { it.tags.orEmpty() }.distinct().sorted()
            }
            ChoiceDialog("Remove tag", present, { it }, confirm = "Remove", onDismiss = { asking = null }) {
                asking = null
                mail.apply(mail.target(), MailAction("untag", tags = listOf(it)))
            }
        }
        Ask.Importance -> ChoiceDialog(
            "Importance",
            listOf(1, 0, -1),
            { when (it) { 1 -> "High"; -1 -> "Low"; else -> "Normal" } },
            confirm = "Set",
            onDismiss = { asking = null },
        ) {
            asking = null
            mail.apply(mail.target(), MailAction("importance", importance = it))
        }
        null -> {}
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ListBar(mail: MailModel, onMenu: () -> Unit, onSearch: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    TopAppBar(
        title = {
            Column {
                Text(mail.title, maxLines = 1, overflow = TextOverflow.Ellipsis)
                val sub = buildList {
                    if (mail.filter.query.isNotBlank()) add("“${mail.filter.query}”")
                    add(if (mail.total == 1) "1 message" else "${mail.total} messages")
                }.joinToString(" · ")
                Text(sub, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        navigationIcon = { IconButton(onClick = onMenu) { Icon(Icons.Filled.Menu, contentDescription = "Folders") } },
        actions = {
            IconButton(onClick = onSearch) { Icon(Icons.Outlined.Search, contentDescription = "Search") }
            Box {
                IconButton(onClick = { menu = true }) {
                    Icon(
                        Icons.Outlined.FilterList,
                        contentDescription = "Filter and sort",
                        tint = if (mail.filter.active) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                FilterMenu(mail, menu) { menu = false }
            }
        },
    )
}

@Composable
private fun FilterMenu(mail: MailModel, open: Boolean, onClose: () -> Unit) {
    val f = mail.filter
    @Composable
    fun item(label: String, checked: Boolean, change: (Filter) -> Filter) {
        DropdownMenuItem(
            text = { Text(label) },
            leadingIcon = { if (checked) Icon(Icons.Filled.Check, contentDescription = null) else Spacer(Modifier.size(24.dp)) },
            onClick = { mail.applyFilter(change(f)) },
        )
    }
    DropdownMenu(expanded = open, onDismissRequest = onClose) {
        Text("Show only", style = MaterialTheme.typography.labelMedium, modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp))
        item("Unread", f.unread) { it.copy(unread = !it.unread) }
        item("Starred", f.starred) { it.copy(starred = !it.starred) }
        item("Important", f.important) { it.copy(important = !it.important) }
        item("With attachments", f.attachments) { it.copy(attachments = !it.attachments) }
        HorizontalDivider()
        Text("Sort by", style = MaterialTheme.typography.labelMedium, modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp))
        item("Date", f.sort == "date") { it.copy(sort = "date") }
        item("Sender", f.sort == "from") { it.copy(sort = "from") }
        item("Subject", f.sort == "subject") { it.copy(sort = "subject") }
        item("Size", f.sort == "size") { it.copy(sort = "size") }
        item("Ascending", f.ascending) { it.copy(ascending = !it.ascending) }
        HorizontalDivider()
        DropdownMenuItem(
            text = { Text("Group by starred and importance") },
            leadingIcon = { if (mail.grouped) Icon(Icons.Filled.Check, contentDescription = null) else Spacer(Modifier.size(24.dp)) },
            onClick = { mail.toggleGrouped() },
        )
        if (f.active) {
            HorizontalDivider()
            DropdownMenuItem(text = { Text("Clear filters") }, onClick = {
                mail.applyFilter(f.copy(unread = false, starred = false, important = false, attachments = false))
                onClose()
            })
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SearchBar(mail: MailModel, onClose: () -> Unit) {
    var text by rememberSaveable { mutableStateOf(mail.filter.query) }
    val focus = remember { androidx.compose.ui.focus.FocusRequester() }
    TopAppBar(
        navigationIcon = {
            IconButton(onClick = {
                mail.applyFilter(mail.filter.copy(query = ""))
                onClose()
            }) { Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Close search") }
        },
        title = {
            TextField(
                text, { text = it },
                placeholder = { Text("Search ${mail.title}") },
                singleLine = true,
                colors = TextFieldDefaults.colors(
                    focusedContainerColor = Color.Transparent,
                    unfocusedContainerColor = Color.Transparent,
                    focusedIndicatorColor = Color.Transparent,
                    unfocusedIndicatorColor = Color.Transparent,
                ),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                keyboardActions = KeyboardActions(onSearch = { mail.applyFilter(mail.filter.copy(query = text)) }),
                modifier = Modifier.fillMaxWidth().focusRequester(focus),
            )
        },
        actions = {
            if (text.isNotEmpty()) IconButton(onClick = { text = "" }) { Icon(Icons.Filled.Close, contentDescription = "Clear") }
        },
    )
    LaunchedEffect(Unit) { focus.requestFocus() }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SelectionBar(mail: MailModel, ask: (Ask) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val anyUnread = mail.messages.any { it.id in mail.selected && !it.seen }
    val allStarred = !mail.allMatching && mail.messages.filter { it.id in mail.selected }.all { it.starred }
    TopAppBar(
        colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.secondaryContainer),
        navigationIcon = { IconButton(onClick = { mail.clearSelection() }) { Icon(Icons.Filled.Close, contentDescription = "Cancel selection") } },
        title = { Text(if (mail.allMatching) "All ${mail.total}" else "${mail.selected.size}") },
        actions = {
            if (anyUnread || mail.allMatching) {
                IconButton(onClick = { mail.apply(mail.target(), MailAction("seen")) }) { Icon(Icons.Outlined.MarkEmailRead, contentDescription = "Mark as read") }
            } else {
                IconButton(onClick = { mail.apply(mail.target(), MailAction("unseen")) }) { Icon(Icons.Outlined.MarkEmailUnread, contentDescription = "Mark as unread") }
            }
            IconButton(onClick = { mail.apply(mail.target(), MailAction(if (allStarred) "unstar" else "star")) }) {
                Icon(if (allStarred) Icons.Filled.Star else Icons.Outlined.StarBorder, contentDescription = if (allStarred) "Remove star" else "Star")
            }
            IconButton(onClick = { ask(Ask.Move) }) { Icon(Icons.Outlined.Folder, contentDescription = "Move") }
            IconButton(onClick = { ask(Ask.Delete) }) { Icon(Icons.Outlined.Delete, contentDescription = "Delete") }
            Box {
                IconButton(onClick = { menu = true }) { Icon(Icons.Outlined.MoreVert, contentDescription = "More") }
                DropdownMenu(menu, { menu = false }) {
                    fun pick(a: () -> Unit): () -> Unit = { menu = false; a() }
                    if (mail.allMatching) DropdownMenuItem(text = { Text("Mark as unread") }, onClick = pick { mail.apply(mail.target(), MailAction("unseen")) })
                    if (mail.allMatching) DropdownMenuItem(text = { Text("Remove star") }, onClick = pick { mail.apply(mail.target(), MailAction("unstar")) })
                    DropdownMenuItem(text = { Text("Importance…") }, leadingIcon = { Icon(Icons.Outlined.PriorityHigh, null) }, onClick = pick { ask(Ask.Importance) })
                    DropdownMenuItem(text = { Text("Add tags…") }, leadingIcon = { Icon(Icons.Outlined.LocalOffer, null) }, onClick = pick { ask(Ask.Tag) })
                    DropdownMenuItem(text = { Text("Remove a tag…") }, onClick = pick { ask(Ask.Untag) })
                    HorizontalDivider()
                    if (mail.selected.size < mail.messages.size) {
                        DropdownMenuItem(text = { Text("Select all shown") }, onClick = pick { mail.selectAllLoaded() })
                    }
                    if (!mail.allMatching && mail.total > mail.selected.size) {
                        DropdownMenuItem(text = { Text("Select all ${mail.total} matching") }, onClick = pick { mail.selectAllMatching() })
                    }
                }
            }
        },
    )
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun MessageList(m: AppModel, mail: MailModel) {
    val state = rememberLazyListState()
    var deleting by remember { mutableStateOf<MessageSummary?>(null) }
    val swiped: (SwipeAction, MessageSummary) -> Unit = { action, msg ->
        val ids = Target.Ids(listOf(msg.id))
        fun moveTo(role: String, name: String) {
            val box = mail.mailboxes.firstOrNull { it.accountId == msg.accountId && it.role == role }
            when {
                box == null -> m.notice = "This account has no $name folder."
                box.id == msg.mailboxId -> m.notice = "The message is already in $name."
                else -> mail.apply(ids, MailAction("move", mailboxId = box.id))
            }
        }
        when (action) {
            SwipeAction.None -> {}
            SwipeAction.Read -> mail.apply(ids, MailAction(if (msg.seen) "unseen" else "seen"))
            SwipeAction.Star -> mail.apply(ids, MailAction(if (msg.starred) "unstar" else "star"))
            SwipeAction.Archive -> moveTo("archive", "Archive")
            SwipeAction.Junk -> moveTo("junk", "Junk")
            SwipeAction.Delete -> deleting = msg
        }
    }
    deleting?.let { msg ->
        DeleteDialog(1, onDismiss = { deleting = null }) { fromServer ->
            deleting = null
            mail.apply(Target.Ids(listOf(msg.id)), MailAction("delete", fromServer = fromServer))
        }
    }
    val lists = mail.lists
    val grouped = lists.size > 1 || lists.firstOrNull()?.group != Group.All
    // One plain list loads more by itself at its end; groups have a button each.
    val single = lists.singleOrNull()?.takeIf { it.group == Group.All }
    val nearEnd by remember {
        derivedStateOf {
            val info = state.layoutInfo
            val last = info.visibleItemsInfo.lastOrNull()?.index ?: return@derivedStateOf false
            info.totalItemsCount > 0 && last >= info.totalItemsCount - 10
        }
    }
    LaunchedEffect(nearEnd, single?.messages?.size) { if (nearEnd && single?.hasMore == true) mail.loadMore(Group.All) }

    if (mail.total == 0) {
        when {
            mail.loading -> Loading()
            mail.loadError != null -> Centered(mail.loadError!!) { TextButton(onClick = { mail.refresh(pull = true) }) { Text("Try again") } }
            else -> LazyColumn(Modifier.fillMaxSize()) {
                item { Centered(if (mail.filter.query.isNotBlank() || mail.filter.active) "No messages match." else "No messages here.") }
            }
        }
        return
    }
    LazyColumn(state = state, modifier = Modifier.fillMaxSize()) {
        for (gl in lists) {
            if (grouped && gl.total == 0) continue
            val g = gl.group
            val open = !grouped || g !in mail.collapsed
            if (grouped) {
                stickyHeader(key = "g-" + g.name) { GroupHeader(g, gl.total, open) { mail.toggleGroup(g) } }
            }
            if (!open) continue
            items(gl.messages, key = { "${g.name}-${it.id}" }) { msg ->
                SwipeRow(msg, m.swipe, enabled = !mail.selecting, onAction = { swiped(it, msg) }) {
                    MessageRow(
                        msg,
                        selected = mail.allMatching || msg.id in mail.selected,
                        onClick = { if (mail.selecting) mail.toggle(msg.id) else m.navigate(Screen.Message(msg.id)) },
                        onLongClick = { mail.toggle(msg.id) },
                        onStar = { mail.apply(Target.Ids(listOf(msg.id)), MailAction(if (msg.starred) "unstar" else "star")) },
                    )
                }
                HorizontalDivider(Modifier.padding(start = 72.dp), color = MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.5f))
            }
            if (mail.loadingMore == g || (gl.messages.isEmpty() && gl.total > 0)) {
                item(key = "more-" + g.name) { Box(Modifier.fillMaxWidth().padding(12.dp), contentAlignment = Alignment.Center) { SmallSpinner() } }
            } else if (gl.hasMore && single == null) {
                item(key = "more-" + g.name) {
                    TextButton(onClick = { mail.loadMore(g) }, modifier = Modifier.fillMaxWidth()) {
                        Text("Show more (${gl.total - gl.messages.size} more)")
                    }
                }
            }
        }
        item(key = "footer") {
            Box(Modifier.fillMaxWidth().padding(16.dp, 16.dp, 16.dp, 88.dp), contentAlignment = Alignment.Center) {
                Text(
                    if (mail.total == 1) "1 message" else "${mail.total} messages",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

@Composable
private fun GroupHeader(g: Group, count: Int, open: Boolean, onToggle: () -> Unit) {
    Surface(color = MaterialTheme.colorScheme.surfaceContainer, onClick = onToggle, modifier = Modifier.fillMaxWidth().testTag("group-${g.name}")) {
        Row(Modifier.padding(horizontal = 16.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically) {
            Icon(if (open) Icons.Filled.ExpandLess else Icons.Filled.ExpandMore, contentDescription = if (open) "Collapse" else "Expand", modifier = Modifier.size(20.dp))
            Spacer(Modifier.width(8.dp))
            Text(g.title, style = MaterialTheme.typography.labelLarge, modifier = Modifier.weight(1f))
            Text("$count", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("count-${g.name}"))
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
fun MessageRow(msg: MessageSummary, selected: Boolean, onClick: () -> Unit, onLongClick: () -> Unit, onStar: () -> Unit) {
    val bg = if (selected) MaterialTheme.colorScheme.secondaryContainer else Color.Transparent
    Row(
        Modifier.fillMaxWidth().background(bg).combinedClickable(onClick = onClick, onLongClick = onLongClick).padding(start = 16.dp, top = 10.dp, bottom = 10.dp, end = 4.dp),
        verticalAlignment = Alignment.Top,
    ) {
        Avatar(msg.sender, selected)
        Spacer(Modifier.width(16.dp))
        Column(Modifier.weight(1f)) {
            val weight = if (msg.seen) FontWeight.Normal else FontWeight.Bold
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (msg.importance > 0) Icon(Icons.Outlined.PriorityHigh, "Important", Modifier.size(16.dp), tint = MailColors.important)
                if (msg.importance < 0) Icon(Icons.Outlined.LowPriority, "Low importance", Modifier.size(16.dp), tint = MailColors.low)
                Text(msg.sender, fontWeight = weight, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
                if (msg.hasAttachments) Icon(Icons.Outlined.Attachment, "Has attachments", Modifier.size(16.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(
                    Format.shortDate(msg.date),
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = weight,
                    color = if (msg.seen) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.primary,
                    modifier = Modifier.padding(start = 6.dp),
                )
            }
            Text(msg.subjectText, fontWeight = weight, maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodyMedium)
            if (msg.snippet.isNotBlank()) {
                Text(msg.snippet, maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            val tags = msg.tags.orEmpty()
            if (tags.isNotEmpty()) {
                Row(horizontalArrangement = Arrangement.spacedBy(4.dp), modifier = Modifier.padding(top = 4.dp)) {
                    tags.take(4).forEach { TagChip(it) }
                    if (tags.size > 4) Text("+${tags.size - 4}", style = MaterialTheme.typography.labelSmall)
                }
            }
        }
        IconButton(onClick = onStar) {
            if (msg.starred) Icon(Icons.Filled.Star, "Remove star", tint = MailColors.star) else Icon(Icons.Outlined.StarBorder, "Star", tint = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
fun TagChip(tag: String) {
    Text(
        tag,
        style = MaterialTheme.typography.labelSmall,
        maxLines = 1,
        modifier = Modifier.clip(RoundedCornerShape(6.dp)).background(MaterialTheme.colorScheme.tertiaryContainer).padding(horizontal = 6.dp, vertical = 1.dp),
        color = MaterialTheme.colorScheme.onTertiaryContainer,
    )
}

@Composable
fun Avatar(name: String, selected: Boolean = false) {
    Box(
        Modifier.size(40.dp).clip(CircleShape).background(if (selected) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.primaryContainer),
        contentAlignment = Alignment.Center,
    ) {
        if (selected) {
            Icon(Icons.Filled.Check, contentDescription = "Selected", tint = MaterialTheme.colorScheme.onPrimary)
        } else {
            Text(
                name.trim().firstOrNull { it.isLetterOrDigit() }?.uppercase() ?: "?",
                color = MaterialTheme.colorScheme.onPrimaryContainer,
                style = MaterialTheme.typography.titleMedium,
            )
        }
    }
}

@Composable
internal fun DeleteDialog(count: Int, onDismiss: () -> Unit, onConfirm: (Boolean) -> Unit) {
    var fromServer by remember { mutableStateOf(false) }
    val what = if (count == 1) "this message" else "$count messages"
    @Composable
    fun choice(value: Boolean, label: String, help: String) {
        Row(Modifier.fillMaxWidth().clickable { fromServer = value }.padding(vertical = 4.dp), verticalAlignment = Alignment.Top) {
            RadioButton(fromServer == value, onClick = { fromServer = value })
            Column(Modifier.padding(top = 12.dp)) {
                Text(label)
                Text(help, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
    }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Delete $what?") },
        text = {
            Column {
                choice(false, "Only in MailDaemon", "Stays on the mail server and is not downloaded again.")
                choice(true, "In MailDaemon and on the server", "Removed from its folder on the mail server for good. This cannot be undone.")
            }
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(fromServer) }) {
                Text(if (fromServer) "Delete everywhere" else "Delete here", color = if (fromServer) MaterialTheme.colorScheme.error else Color.Unspecified)
            }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}
