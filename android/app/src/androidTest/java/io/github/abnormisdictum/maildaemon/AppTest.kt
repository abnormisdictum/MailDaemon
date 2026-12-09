package io.github.abnormisdictum.maildaemon

import android.graphics.Bitmap
import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeUp
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.test.swipeRight
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import android.app.Notification
import android.app.NotificationManager
import androidx.test.core.app.ActivityScenario
import io.github.abnormisdictum.maildaemon.push.Notifications
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import mockwebserver3.Dispatcher
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File
import java.util.concurrent.CopyOnWriteArrayList

/**
 * The app against a fake MailDaemon server on the phone itself: the list's
 * group counts must come from the server and stay put when groups are
 * folded, and a long HTML message must scroll to its end. Screenshots go
 * to the app's external files (shots/), which CI keeps.
 */
@RunWith(AndroidJUnit4::class)
class AppTest {
    @get:Rule
    val compose = createEmptyComposeRule()

    private val server = MockWebServer()
    private val requests = CopyOnWriteArrayList<String>()
    private val context get() = InstrumentationRegistry.getInstrumentation().targetContext

    private fun json(body: String, cookie: String? = null): MockResponse {
        val b = MockResponse.Builder().code(200).setHeader("Content-Type", "application/json").body(body)
        if (cookie != null) b.setHeader("Set-Cookie", cookie)
        return b.build()
    }

    private fun msg(id: String, subject: String, starred: Boolean = false, importance: Int = 0, box: String = "b1") =
        """{"id":"$id","account_id":"a1","mailbox_id":"$box","subject":"$subject","from_name":"Klarna","from_address":"noreply@klarna.example",
            "date":"2026-12-07T10:00:00Z","snippet":"A short preview","seen":false,"starred":$starred,"importance":$importance,"tags":[]}"""

    private fun list(total: Int, vararg msgs: String) = json("""{"messages":[${msgs.joinToString(",")}],"next":"","total":$total}""")

    private val tallHtml: String = buildString {
        append("<!doctype html><html><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\">")
        // The message's own styles fight scrolling, as real newsletters do.
        append("<style>html,body{height:100%!important;margin:0} body{overflow:auto} .wrap{min-height:100vh;padding:20px}</style>")
        append("<style>html:root{height:auto!important;min-height:0!important;max-height:none!important;overflow-y:auto!important;overflow-x:auto!important}")
        append("html:root>body{height:auto!important;min-height:0!important;max-height:none!important;overflow:visible!important;position:static!important}</style>")
        append("</head><body style=\"height:100%\"><div class=\"wrap\"><h1>Payment in progress</h1>")
        for (i in 0 until 80) append("<p>Order line $i: Husdata H66 gateway, 1 pc.</p>")
        append("<p>END OF MESSAGE</p></div></body></html>")
    }

    @Before
    fun start() {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val url = request.url
                val path = url.encodedPath.removePrefix("/api/v1")
                requests += "${request.method} $path?${url.encodedQuery.orEmpty()}"
                if (path == "/mail/messages/bulk") requests += "BODY " + request.body?.utf8().orEmpty()
                return when {
                    path == "/bootstrap" -> json("""{"setup_required":false,"instance_name":"Test server","sso":false}""")
                    path == "/auth/login" -> json("""{"mfa_required":false}""", "md_session=s1; Path=/; HttpOnly")
                    path == "/me" -> json("""{"user":{"id":"u1","tenant_id":"t1","tenant_name":"Org","email":"pat@x.test","name":"Pat","role":"user"}}""")
                    path == "/mail/accounts" -> json("""[{"id":"a1","name":"Work","email":"work@x.test"},{"id":"a2","name":"Home","email":"home@x.test"}]""")
                    path == "/mail/mailboxes" -> json(
                        """[{"id":"b1","account_id":"a1","name":"INBOX","role":"inbox","total":8,"unseen":3},
                            {"id":"b2","account_id":"a2","name":"INBOX","role":"inbox","total":0,"unseen":0},
                            {"id":"b3","account_id":"a1","name":"Archive","role":"archive","total":0,"unseen":0}]""",
                    )
                    path == "/mail/tags" -> json("[]")
                    path == "/ai/status" -> json("""{"available":false}""")
                    path == "/me/push" -> json("""{"available":false,"reason":"Off in this test."}""")
                    path == "/mail/messages" -> when {
                        url.queryParameter("mailbox") == "b2" -> list(0)
                        url.queryParameter("starred") == "1" -> list(2, msg("s1", "Starred one", starred = true), msg("s2", "Starred two", starred = true))
                        url.queryParameter("importance") == "1" -> list(1, msg("i1", "Important one", importance = 1))
                        url.queryParameter("importance") == "-1" -> list(0)
                        else -> list(5, msg("m-tall", "Payment in progress"), msg("o2", "Other two"), msg("o3", "Other three"),
                            msg("o4", "Other four"), msg("o5", "Other five"))
                    }
                    path == "/mail/messages/m-tall" && request.method == "GET" -> json(
                        """{"id":"m-tall","account_id":"a1","mailbox_id":"b1","subject":"Payment in progress","from_name":"Klarna",
                            "from_address":"noreply@klarna.example","date":"2026-12-07T10:00:00Z","seen":true,"view":{"format":"html"},
                            "text_body":"Payment in progress","addresses":[{"field":"to","name":"","address":"pat@x.test"}],"parts":[]}""",
                    )
                    path == "/mail/messages/m-note" && request.method == "GET" -> json(
                        """{"id":"m-note","account_id":"a1","mailbox_id":"b1","subject":"Hello","from_name":"Anna",
                            "from_address":"anna@x.test","date":"2026-12-07T10:00:00Z","seen":false,"view":{"format":"text"},
                            "text_body":"Hi Pat","addresses":[{"field":"to","name":"","address":"pat@x.test"}],"parts":[]}""",
                    )
                    path == "/mail/messages/m-tall/html" -> MockResponse.Builder().code(200).setHeader("Content-Type", "text/html; charset=utf-8").body(tallHtml).build()
                    path.startsWith("/mail/messages/") -> json("{}")
                    else -> MockResponse.Builder().code(404).setHeader("Content-Type", "application/problem+json")
                        .body("""{"status":404,"title":"Not found"}""").build()
                }
            }
        }
        server.start()
        context.getSharedPreferences("maildaemon", 0).edit().clear()
            .putString("server_url", "http://127.0.0.1:${server.port}").putBoolean("allow_http", true)
            .putStringSet("collapsed_groups", emptySet()).commit()
    }

    @After
    fun stop() {
        server.close()
    }

    private fun shot(name: String) {
        val bmp: Bitmap = InstrumentationRegistry.getInstrumentation().uiAutomation.takeScreenshot() ?: return
        val dir = File(context.getExternalFilesDir(null), "shots").apply { mkdirs() }
        File(dir, "$name.png").outputStream().use { bmp.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    /** Waits for cond; on a timeout keeps a screenshot and says what the
     * screen held and which requests the fake server saw. */
    private fun until(step: String, ms: Long = 15_000, cond: () -> Boolean) {
        try {
            compose.waitUntil(ms, cond)
        } catch (e: Throwable) {
            shot("fail-$step")
            val screen = runCatching {
                compose.onAllNodes(SemanticsMatcher("any") { true }, useUnmergedTree = true).fetchSemanticsNodes()
                    .mapNotNull { n -> n.config.getOrNull(SemanticsProperties.Text)?.joinToString { it.text } }
                    .filter { it.isNotBlank() }.joinToString(" | ")
            }.getOrDefault("(no compose content)")
            throw AssertionError("Timed out at '$step'.\nScreen: $screen\nRequests: ${requests.joinToString("; ")}", e)
        }
    }

    private fun waitFor(text: String, ms: Long = 15_000) =
        until("text $text", ms) { compose.onAllNodes(hasText(text)).fetchSemanticsNodes().isNotEmpty() }

    private fun text(node: SemanticsNodeInteraction): String =
        node.fetchSemanticsNode().config.getOrNull(SemanticsProperties.Text)?.joinToString { it.text }.orEmpty()

    private fun listRequests() = requests.count { it.startsWith("GET /mail/messages?") }

    private fun signIn(): ActivityScenario<MainActivity> {
        val scenario = ActivityScenario.launch(MainActivity::class.java)
        waitFor("Sign in")
        compose.onNode(hasSetTextAction() and hasText("Email")).performTextInput("pat@x.test")
        compose.onNode(hasSetTextAction() and hasText("Password")).performTextInput("secret password")
        compose.onNode(hasText("Sign in") and hasClickAction()).performClick()
        until("list") { compose.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.TestTag, "count-Starred"), useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty() }
        return scenario
    }

    @Test
    fun groupCountsComeFromTheServerAndStayPut() {
        signIn()
        compose.waitForIdle()
        shot("1-all-mail")
        assertEquals("2", text(compose.onNodeWithTag("count-Starred", useUnmergedTree = true)))
        assertEquals("1", text(compose.onNodeWithTag("count-Important", useUnmergedTree = true)))
        assertEquals("5", text(compose.onNodeWithTag("count-Other", useUnmergedTree = true)))
        val before = listRequests()
        assertEquals("one request per group", 4, before)

        for (g in listOf("Starred", "Important", "Other")) compose.onNodeWithTag("group-$g", useUnmergedTree = true).performClick()
        Thread.sleep(3000)
        compose.waitForIdle()
        shot("2-all-folded")
        assertEquals("folding groups must not ask the server again", before, listRequests())
        assertEquals("2", text(compose.onNodeWithTag("count-Starred", useUnmergedTree = true)))
        assertEquals("1", text(compose.onNodeWithTag("count-Important", useUnmergedTree = true)))
        assertEquals("5", text(compose.onNodeWithTag("count-Other", useUnmergedTree = true)))
    }

    private fun findWebView(root: View): WebView? {
        if (root is WebView) return root
        if (root is ViewGroup) for (i in 0 until root.childCount) findWebView(root.getChildAt(i))?.let { return it }
        return null
    }

    @Test
    fun longMessageScrollsToItsEnd() {
        val scenario = signIn()
        compose.onNodeWithText("Payment in progress").performClick()
        var web: WebView? = null
        until("webview", 20_000) {
            scenario.onActivity { web = findWebView(it.window.decorView) }
            val w = web ?: return@until false
            var ready = false
            InstrumentationRegistry.getInstrumentation().runOnMainSync { ready = w.progress == 100 && w.contentHeight > 0 }
            ready
        }
        Thread.sleep(1000)
        shot("3-message-top")
        var canScroll = false
        InstrumentationRegistry.getInstrumentation().runOnMainSync { canScroll = web!!.canScrollVertically(1) }
        assertTrue("a long message must be scrollable", canScroll)

        // A finger swipe on the message scrolls it.
        compose.onRoot().performTouchInput { swipeUp(startY = bottom - 200f, endY = top + 400f, durationMillis = 300) }
        Thread.sleep(800)
        var scrolled = 0
        InstrumentationRegistry.getInstrumentation().runOnMainSync { scrolled = web!!.scrollY }
        shot("4-message-swiped")
        assertTrue("swiping must scroll the message (scrollY $scrolled)", scrolled > 0)

        // And it reaches the end.
        InstrumentationRegistry.getInstrumentation().runOnMainSync { web!!.pageDown(true) }
        Thread.sleep(800)
        var atEnd = false
        InstrumentationRegistry.getInstrumentation().runOnMainSync { atEnd = !web!!.canScrollVertically(1) }
        shot("5-message-end")
        assertTrue("the end of the message must be reachable", atEnd)
    }

    private fun noteActions(): List<Notification.Action> {
        val nm = context.getSystemService(NotificationManager::class.java)
        val n = nm.activeNotifications.firstOrNull { it.id == Notifications.notificationId("m-note") } ?: return emptyList()
        return n.notification.actions?.toList().orEmpty()
    }

    private fun press(title: String) {
        val a = noteActions().firstOrNull { it.title.toString() == title } ?: error("no button $title in ${noteActions().map { it.title }}")
        a.actionIntent.send()
    }

    @Test
    fun notificationButtonsWork() {
        InstrumentationRegistry.getInstrumentation().uiAutomation
            .grantRuntimePermission(context.packageName, "android.permission.POST_NOTIFICATIONS")
        val scenario = signIn()
        val note = Notifications.MailNote("m-note", "Anna", "Hello", "Work", false)
        Notifications.createChannels(context)
        Notifications.post(context, note)
        until("notification buttons") { noteActions().map { it.title.toString() } == listOf("Reply", "Mark as read", "Delete") }

        // Mark as read patches the message and leaves the notification (it is cancelled when done).
        press("Mark as read")
        until("PATCH sent") { requests.any { it.startsWith("PATCH /mail/messages/m-note") } }
        until("notification removed after read") { noteActions().isEmpty() }

        // Delete asks where first; keeping changes nothing.
        Notifications.post(context, note)
        until("buttons again") { noteActions().size == 3 }
        press("Delete")
        until("question") { noteActions().map { it.title.toString() } == listOf("Only in MailDaemon", "Everywhere", "Keep") }
        press("Keep")
        until("back to the usual buttons") { noteActions().map { it.title.toString() } == listOf("Reply", "Mark as read", "Delete") }
        assertTrue("keeping must not delete", requests.none { it.startsWith("DELETE") })

        press("Delete")
        until("question 2") { noteActions().size == 3 && noteActions()[1].title.toString() == "Everywhere" }
        press("Only in MailDaemon")
        until("DELETE here") { requests.any { it == "DELETE /mail/messages/m-note?from=maildaemon" } }
        until("removed after delete") { noteActions().isEmpty() }

        Notifications.post(context, note)
        until("buttons 3") { noteActions().size == 3 }
        press("Delete")
        until("question 3") { noteActions().size == 3 && noteActions()[1].title.toString() == "Everywhere" }
        press("Everywhere")
        until("DELETE everywhere") { requests.any { it == "DELETE /mail/messages/m-note?from=server" } }

        // Reply opens the app on a reply with the text field ready.
        Notifications.post(context, note)
        until("buttons 4") { noteActions().size == 3 }
        press("Reply")
        until("reply open") { compose.onAllNodes(hasText("Re: Hello")).fetchSemanticsNodes().isNotEmpty() }
        until("body focused") {
            compose.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.Focused, true)).fetchSemanticsNodes().isNotEmpty()
        }
        shot("6-reply-from-notification")
        until("notification gone after reply") { noteActions().isEmpty() }
        scenario.close()
    }

    private fun bodies() = requests.filter { it.startsWith("BODY ") }

    @Test
    fun swipeActionsDoWhatSettingsSay() {
        // Defaults: right marks as read, left archives.
        val scenario = signIn()
        compose.onNodeWithTag("swipe-o2", useUnmergedTree = true).performTouchInput { swipeLeft() }
        until("archive request") { bodies().any { it.contains("\"type\":\"move\"") && it.contains("\"mailbox_id\":\"b3\"") && it.contains("o2") } }
        compose.onNodeWithTag("swipe-o3", useUnmergedTree = true).performTouchInput { swipeRight() }
        until("read request") { bodies().any { it.contains("\"type\":\"seen\"") && it.contains("o3") } }
        shot("7-after-swipes")
        scenario.close()

        // Changed in Settings: right stars, left deletes (after asking).
        requests.clear()
        context.getSharedPreferences("maildaemon", 0).edit().putString("swipe_right", "star").putString("swipe_left", "delete").commit()
        val again = signInAgain()
        compose.onNodeWithTag("swipe-o4", useUnmergedTree = true).performTouchInput { swipeRight() }
        until("star request") { bodies().any { it.contains("\"type\":\"star\"") && it.contains("o4") } }
        compose.onNodeWithTag("swipe-o5", useUnmergedTree = true).performTouchInput { swipeLeft() }
        waitFor("Delete this message?")
        assertTrue("nothing is deleted before the user chooses", bodies().none { it.contains("\"type\":\"delete\"") })
        compose.onNode(hasText("Delete here") and hasClickAction()).performClick()
        until("delete request") { bodies().any { it.contains("\"type\":\"delete\"") && it.contains("\"from_server\":false") && it.contains("o5") } }
        again.close()
    }

    /** A second launch of the app, signed in by the session from the first. */
    private fun signInAgain(): ActivityScenario<MainActivity> {
        val scenario = ActivityScenario.launch(MainActivity::class.java)
        until("list") { compose.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.TestTag, "count-Starred"), useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty() }
        return scenario
    }
}
