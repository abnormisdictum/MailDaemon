package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.MailAccount
import io.github.abnormisdictum.maildaemon.data.MailAction
import io.github.abnormisdictum.maildaemon.data.Mailbox
import io.github.abnormisdictum.maildaemon.data.MessageSummary
import io.github.abnormisdictum.maildaemon.data.TagCount
import io.github.abnormisdictum.maildaemon.data.Target
import io.github.abnormisdictum.maildaemon.data.accounts
import io.github.abnormisdictum.maildaemon.data.bulk
import io.github.abnormisdictum.maildaemon.data.createFolder
import io.github.abnormisdictum.maildaemon.data.deleteFolder
import io.github.abnormisdictum.maildaemon.data.mailboxes
import io.github.abnormisdictum.maildaemon.data.messages
import io.github.abnormisdictum.maildaemon.data.renameFolder
import io.github.abnormisdictum.maildaemon.data.syncAccount
import io.github.abnormisdictum.maildaemon.data.tags
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

/** What the list shows: everything, one folder, or one tag. */
sealed interface Place {
    data object All : Place
    data class Folder(val mailbox: Mailbox) : Place
    data class Tag(val tag: String) : Place
}

/** The list's filters and sorting, as the web app offers them. */
data class Filter(
    val query: String = "",
    val unread: Boolean = false,
    val starred: Boolean = false,
    val important: Boolean = false,
    val attachments: Boolean = false,
    val sort: String = "date",
    val ascending: Boolean = false,
) {
    val active: Boolean get() = unread || starred || important || attachments
}

/** The groups the list is divided into, in order. */
enum class Group(val title: String) {
    Starred("Starred"),
    Important("Important"),
    Other("Other"),
    Low("Low importance"),
    ;

    companion object {
        fun of(m: MessageSummary): Group = when {
            m.starred -> Starred
            m.importance > 0 -> Important
            m.importance < 0 -> Low
            else -> Other
        }
    }
}

/** The folder tree, the message list and the selection. */
class MailModel(private val api: Api, private val scope: CoroutineScope, private val tell: (String?) -> Unit) {
    var accounts by mutableStateOf<List<MailAccount>>(emptyList())
        private set
    var mailboxes by mutableStateOf<List<Mailbox>>(emptyList())
        private set
    var tags by mutableStateOf<List<TagCount>>(emptyList())
        private set

    var place by mutableStateOf<Place>(Place.All)
        private set
    var filter by mutableStateOf(Filter())
        private set

    val messages = mutableStateListOf<MessageSummary>()
    var total by mutableStateOf(0)
        private set
    private var next = ""
    var loading by mutableStateOf(false)
        private set
    var refreshing by mutableStateOf(false)
        private set
    var loadError by mutableStateOf<String?>(null)
        private set

    /** Selected messages; or, with [allMatching], every message the list matches. */
    val selected = mutableStateListOf<String>()
    var allMatching by mutableStateOf(false)
        private set
    val selecting: Boolean get() = selected.isNotEmpty() || allMatching

    val collapsed = mutableStateListOf<Group>()

    private var loadJob: Job? = null

    init {
        refresh()
    }

    val title: String
        get() = when (val p = place) {
            Place.All -> "All mail"
            is Place.Folder -> p.mailbox.label
            is Place.Tag -> "#" + p.tag
        }

    /** The account the list is in, if one folder is shown. */
    val accountId: String get() = (place as? Place.Folder)?.mailbox?.accountId.orEmpty()
    val mailboxId: String get() = (place as? Place.Folder)?.mailbox?.id.orEmpty()

    fun params(): Map<String, String> = buildMap {
        when (val p = place) {
            Place.All -> {}
            is Place.Folder -> put("mailbox", p.mailbox.id)
            is Place.Tag -> put("tag", p.tag)
        }
        val f = filter
        if (f.query.isNotBlank()) put("q", f.query.trim())
        if (f.unread) put("unread", "1")
        if (f.starred) put("starred", "1")
        if (f.important) put("importance", "1")
        if (f.attachments) put("attachments", "1")
        if (f.sort != "date") put("sort", f.sort)
        if (f.ascending) put("order", "asc")
    }

    /** Reloads folders, tags and the first page of messages. */
    fun refresh() {
        refreshing = true
        scope.launch {
            try {
                accounts = api.accounts()
                mailboxes = api.mailboxes()
                tags = api.tags()
                // Keep the shown folder current (its counts and name).
                (place as? Place.Folder)?.let { f -> mailboxes.find { it.id == f.mailbox.id }?.let { place = Place.Folder(it) } ?: run { place = Place.All } }
                if (place == Place.All && messages.isEmpty()) {
                    mailboxes.firstOrNull { it.role == "inbox" }?.takeIf { accounts.size == 1 }?.let { place = Place.Folder(it) }
                }
            } catch (e: ApiException) {
                tell(e.message)
            }
            reload()
            refreshing = false
        }
    }

    private fun reload() {
        loadJob?.cancel()
        next = ""
        clearSelection()
        loadJob = scope.launch { load(first = true) }
    }

    fun loadMore() {
        if (loading || next.isEmpty()) return
        loadJob = scope.launch { load(first = false) }
    }

    private suspend fun load(first: Boolean) {
        loading = true
        loadError = null
        try {
            val params = params() + if (first) emptyMap() else mapOf("after" to next)
            val page = api.messages(params + ("limit" to "50"))
            if (first) {
                messages.clear()
                total = page.total
            }
            val known = messages.mapTo(HashSet()) { it.id }
            messages.addAll(page.messages.filter { it.id !in known })
            next = page.next
        } catch (e: ApiException) {
            loadError = e.message
        } finally {
            loading = false
        }
    }

    val hasMore: Boolean get() = next.isNotEmpty()

    fun open(p: Place) {
        place = p
        filter = filter.copy(query = "")
        reload()
    }

    fun applyFilter(f: Filter) {
        if (f == filter) return
        filter = f
        reload()
    }

    // ---- selection ----

    fun toggle(id: String) {
        allMatching = false
        if (!selected.remove(id)) selected.add(id)
    }

    fun selectAllLoaded() {
        allMatching = false
        selected.clear()
        selected.addAll(messages.map { it.id })
    }

    fun selectAllMatching() {
        selectAllLoaded()
        allMatching = true
    }

    fun clearSelection() {
        selected.clear()
        allMatching = false
    }

    fun target(): Target = if (allMatching) Target.Filter(params(), total) else Target.Ids(selected.toList())

    fun toggleGroup(g: Group) {
        if (!collapsed.remove(g)) collapsed.add(g)
    }

    // ---- changes ----

    /**
     * Applies an action to messages and updates the list in place, so the
     * user sees the change at once; a full reload follows when needed.
     */
    fun apply(target: Target, action: MailAction, done: () -> Unit = {}) {
        scope.launch {
            try {
                val r = api.bulk(target, action)
                if (r.failed.isNotEmpty()) {
                    tell("${r.done} changed; ${r.failed.size} could not be: ${r.failed.first().reason}")
                } else if (target.size > 1) {
                    tell("${r.done} changed.")
                }
                val ids = (target as? Target.Ids)?.ids?.toSet()
                if (ids == null || action.type in setOf("move", "delete")) {
                    if (ids != null) messages.removeAll { it.id in ids }
                    clearSelection()
                    refresh()
                } else {
                    updateLocal(ids, action)
                    clearSelection()
                }
                done()
            } catch (e: ApiException) {
                tell(e.message)
            }
        }
    }

    private fun updateLocal(ids: Set<String>, a: MailAction) {
        for (i in messages.indices) {
            val m = messages[i]
            if (m.id !in ids) continue
            messages[i] = when (a.type) {
                "seen" -> m.copy(seen = true)
                "unseen" -> m.copy(seen = false)
                "star" -> m.copy(starred = true)
                "unstar" -> m.copy(starred = false)
                "importance" -> m.copy(importance = a.importance ?: 0)
                "tag" -> m.copy(tags = (m.tags.orEmpty() + a.tags.orEmpty()).distinct())
                "untag" -> m.copy(tags = m.tags.orEmpty() - a.tags.orEmpty().toSet())
                else -> m
            }
        }
        if (a.type == "tag" || a.type == "untag" || a.type == "seen" || a.type == "unseen") {
            scope.launch {
                try {
                    tags = api.tags()
                    mailboxes = api.mailboxes()
                } catch (e: ApiException) {
                    // counts only
                }
            }
        }
    }

    /** Called when a message was read or changed on its own screen. */
    fun changed(m: MessageSummary) {
        val i = messages.indexOfFirst { it.id == m.id }
        if (i >= 0) messages[i] = m
    }

    fun removed(id: String) {
        messages.removeAll { it.id == id }
    }

    fun sync(account: MailAccount) {
        scope.launch {
            try {
                api.syncAccount(account.id)
                tell("Checking ${account.name.ifBlank { account.email }} for new mail…")
            } catch (e: ApiException) {
                tell(e.message)
            }
        }
    }

    fun createFolder(accountId: String, parentId: String, name: String) = folderChange { api.createFolder(accountId, parentId, name) }
    fun renameFolder(box: Mailbox, name: String) = folderChange { api.renameFolder(box.id, name) }
    fun deleteFolder(box: Mailbox) = folderChange {
        api.deleteFolder(box.id)
        if (mailboxId == box.id) place = Place.All
    }

    private fun folderChange(block: suspend () -> Unit) {
        scope.launch {
            try {
                block()
                mailboxes = api.mailboxes()
                if ((place as? Place.Folder)?.let { f -> mailboxes.none { it.id == f.mailbox.id } } == true) open(Place.All)
            } catch (e: ApiException) {
                tell(e.message)
            }
        }
    }

    fun account(id: String): MailAccount? = accounts.find { it.id == id }
    fun mailbox(id: String): Mailbox? = mailboxes.find { it.id == id }

    /**
     * Folders of an account, parents before children, with their depth;
     * special folders (inbox, sent, …) and their subfolders first.
     */
    fun tree(accountId: String): List<Pair<Mailbox, Int>> {
        val boxes = mailboxes.filter { it.accountId == accountId }
        val byName = boxes.associateBy { it.name }
        val roleOrder = listOf("inbox", "drafts", "sent", "archive", "junk", "trash")
        fun segments(b: Mailbox) = if (b.delimiter.isEmpty()) listOf(b.name) else b.name.split(b.delimiter)
        fun ancestors(b: Mailbox): List<Mailbox> {
            val seg = segments(b)
            return (1 until seg.size).mapNotNull { n -> byName[seg.take(n).joinToString(b.delimiter)] }
        }
        fun rank(b: Mailbox): Int {
            val top = ancestors(b).firstOrNull() ?: b
            return roleOrder.indexOf(top.role).takeIf { it >= 0 } ?: roleOrder.size
        }
        return boxes
            .sortedWith(compareBy<Mailbox>({ rank(it) }, { segments(it).joinToString("\u0001") { s -> s.lowercase() } }))
            .map { it to ancestors(it).size }
    }
}
