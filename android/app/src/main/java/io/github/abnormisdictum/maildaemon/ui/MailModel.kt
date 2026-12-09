package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import io.github.abnormisdictum.maildaemon.data.Api
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.AppStore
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
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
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

/**
 * The groups the list is divided into, in order, as in the web app. Each is
 * asked from the server on its own, with its own total and pages, so the
 * counts are the server's and do not grow while pages load.
 */
enum class Group(val title: String, val query: Map<String, String>) {
    Starred("Starred", mapOf("starred" to "1")),
    Important("Important", mapOf("starred" to "0", "importance" to "1")),
    Other("Everything else", mapOf("starred" to "0", "importance" to "0")),
    Low("Low priority", mapOf("starred" to "0", "importance" to "-1")),
    All("Messages", emptyMap()),
    ;

    companion object {
        val grouped = listOf(Starred, Important, Other, Low)

        fun of(m: MessageSummary): Group = when {
            m.starred -> Starred
            m.importance > 0 -> Important
            m.importance < 0 -> Low
            else -> Other
        }
    }
}

/** One group of the list: the messages loaded so far, how many there are, the next page. */
data class GroupList(val group: Group, val messages: List<MessageSummary>, val total: Int, val next: String) {
    val hasMore: Boolean get() = next.isNotEmpty()
}

/** The folder tree, the message list and the selection. */
class MailModel(
    private val api: Api,
    private val scope: CoroutineScope,
    private val store: AppStore,
    private val tell: (String?) -> Unit,
) {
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

    /** The groups shown, in order; one list (Group.All) when not grouped. */
    var lists by mutableStateOf<List<GroupList>>(emptyList())
        private set
    val messages: List<MessageSummary> get() = lists.flatMap { it.messages }
    val total: Int get() = lists.sumOf { it.total }

    /** Group by starred and importance (remembered), as in the web app. */
    var grouped by mutableStateOf(store.listGrouped)
        private set
    var loading by mutableStateOf(false)
        private set
    var loadingMore by mutableStateOf<Group?>(null)
        private set
    var refreshing by mutableStateOf(false)
        private set
    var loadError by mutableStateOf<String?>(null)
        private set

    /** What each place showed last, so coming back shows it at once. */
    private val cache = HashMap<String, List<GroupList>>()

    /** Selected messages; or, with [allMatching], every message the list matches. */
    val selected = mutableStateListOf<String>()
    var allMatching by mutableStateOf(false)
        private set
    val selecting: Boolean get() = selected.isNotEmpty() || allMatching

    val collapsed = mutableStateListOf<Group>().apply {
        addAll(store.collapsedGroups.mapNotNull { n -> Group.entries.firstOrNull { it.name == n } })
    }

    private var loadJob: Job? = null

    private companion object {
        const val PAGE = 50
    }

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

    /**
     * Reloads folders, tags and the list. With pull set, the pull-to-refresh
     * indicator shows; otherwise the new counts and messages simply replace
     * the old ones when they arrive.
     */
    fun refresh(pull: Boolean = false) {
        if (pull) refreshing = true
        scope.launch {
            try {
                accounts = api.accounts()
                mailboxes = api.mailboxes()
                tags = api.tags()
                // Keep the shown folder current (its counts and name).
                (place as? Place.Folder)?.let { f -> mailboxes.find { it.id == f.mailbox.id }?.let { place = Place.Folder(it) } ?: run { place = Place.All } }
                if (place == Place.All && lists.isEmpty()) {
                    mailboxes.firstOrNull { it.role == "inbox" }?.takeIf { accounts.size == 1 }?.let { place = Place.Folder(it) }
                }
            } catch (e: ApiException) {
                tell(e.message)
            }
            reload(quiet = true).join()
            refreshing = false
        }
    }

    /** New mail arrived (a notification): update counts and the list quietly. */
    fun newMail() {
        cache.clear()
        refresh()
    }

    private fun groups(): List<Group> = if (grouped && !filter.starred && !filter.important) Group.grouped else listOf(Group.All)

    private fun cacheKey() = "$place|$filter|${groups()}"

    private suspend fun fetch(g: Group, after: String = "", limit: Int = PAGE): GroupList {
        val page = api.messages(params() + g.query + mapOf("limit" to "$limit") + if (after.isEmpty()) emptyMap() else mapOf("after" to after))
        return GroupList(g, page.messages, page.total, page.next)
    }

    /**
     * Loads every group at once and shows them together. What the place
     * showed last is shown meanwhile, so counts do not start from nothing.
     */
    private fun reload(quiet: Boolean = false): Job {
        loadJob?.cancel()
        if (!quiet) clearSelection()
        val key = cacheKey()
        cache[key]?.let { if (!quiet) lists = it }
        if (!quiet && cache[key] == null) lists = emptyList()
        val wanted = groups()
        val job = scope.launch {
            loading = lists.isEmpty()
            loadError = null
            try {
                val fresh = coroutineScope {
                    wanted.map { g -> async { fetch(g, limit = if (g in collapsed && g != Group.All) 1 else PAGE) } }.awaitAll()
                }.map { gl -> if (gl.group in collapsed && gl.group != Group.All) gl.copy(messages = emptyList(), next = "") else gl }
                lists = fresh
                cache[key] = fresh
                val visible = messages.mapTo(HashSet()) { it.id }
                selected.retainAll(visible)
            } catch (e: ApiException) {
                loadError = e.message
            } finally {
                loading = false
            }
        }
        loadJob = job
        return job
    }

    /** Loads the next page of one group. */
    fun loadMore(g: Group) {
        val cur = lists.firstOrNull { it.group == g } ?: return
        if (loadingMore != null || !cur.hasMore) return
        loadingMore = g
        scope.launch {
            try {
                val page = fetch(g, cur.next)
                val known = cur.messages.mapTo(HashSet()) { it.id }
                replace(cur.copy(messages = cur.messages + page.messages.filter { it.id !in known }, next = page.next))
            } catch (e: ApiException) {
                tell(e.message)
            } finally {
                loadingMore = null
            }
        }
    }

    private fun replace(gl: GroupList) {
        lists = lists.map { if (it.group == gl.group) gl else it }
        cache[cacheKey()] = lists
    }

    fun open(p: Place) {
        if (p == place && filter.query.isEmpty() && lists.isNotEmpty()) return
        place = p
        filter = filter.copy(query = "")
        reload()
    }

    fun applyFilter(f: Filter) {
        if (f == filter) return
        filter = f
        reload()
    }

    fun toggleGrouped() {
        grouped = !grouped
        store.listGrouped = grouped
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
        if (!collapsed.remove(g)) {
            collapsed.add(g)
        } else {
            // Opened: load its first page if it was not loaded while folded.
            val cur = lists.firstOrNull { it.group == g }
            if (cur != null && cur.messages.isEmpty() && cur.total > 0) {
                loadingMore = g
                scope.launch {
                    try {
                        replace(fetch(g))
                    } catch (e: ApiException) {
                        tell(e.message)
                    } finally {
                        loadingMore = null
                    }
                }
            }
        }
        store.collapsedGroups = collapsed.map { it.name }.toSet()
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
                cache.clear()
                clearSelection()
                when {
                    ids == null -> refresh()
                    action.type in setOf("move", "delete") -> {
                        ids.forEach { removeLocal(it) }
                        refresh()
                    }
                    // These move messages between groups: ask the server again.
                    action.type in setOf("star", "unstar", "importance") -> {
                        updateLocal(ids, action)
                        reload(quiet = true)
                    }
                    else -> updateLocal(ids, action)
                }
                done()
            } catch (e: ApiException) {
                tell(e.message)
            }
        }
    }

    private fun updateLocal(ids: Set<String>, a: MailAction) {
        lists = lists.map { gl ->
            gl.copy(messages = gl.messages.map { m ->
                if (m.id !in ids) m else when (a.type) {
                    "seen" -> m.copy(seen = true)
                    "unseen" -> m.copy(seen = false)
                    "star" -> m.copy(starred = true)
                    "unstar" -> m.copy(starred = false)
                    "importance" -> m.copy(importance = a.importance ?: 0)
                    "tag" -> m.copy(tags = (m.tags.orEmpty() + a.tags.orEmpty()).distinct())
                    "untag" -> m.copy(tags = m.tags.orEmpty() - a.tags.orEmpty().toSet())
                    else -> m
                }
            })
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
        lists = lists.map { gl -> gl.copy(messages = gl.messages.map { if (it.id == m.id) m else it }) }
        cache[cacheKey()] = lists
    }

    fun removed(id: String) = removeLocal(id)

    private fun removeLocal(id: String) {
        lists = lists.map { gl ->
            if (gl.messages.none { it.id == id }) gl else gl.copy(messages = gl.messages.filter { it.id != id }, total = maxOf(0, gl.total - 1))
        }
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
