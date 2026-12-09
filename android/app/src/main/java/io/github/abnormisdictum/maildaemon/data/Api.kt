package io.github.abnormisdictum.maildaemon.data

import io.github.abnormisdictum.maildaemon.BuildConfig
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.decodeFromString
import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.File
import java.io.IOException
import java.util.concurrent.TimeUnit

/** An error the API reported, or a network problem (status 0). */
class ApiException(val problem: Problem) : IOException(problem.detail.ifBlank { problem.title.ifBlank { "The request failed." } }) {
    val status get() = problem.status
    val code get() = problem.code
}

val json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
    encodeDefaults = true
}

/** Builds a JSON object from simple values, for request bodies. */
fun jsonOf(vararg pairs: Pair<String, Any?>): JsonObject = JsonObject(pairs.associate { (k, v) -> k to toJson(v) })

private fun toJson(v: Any?): JsonElement = when (v) {
    null -> JsonNull
    is JsonElement -> v
    is String -> JsonPrimitive(v)
    is Boolean -> JsonPrimitive(v)
    is Number -> JsonPrimitive(v)
    is Map<*, *> -> JsonObject(v.entries.associate { (k, x) -> k.toString() to toJson(x) })
    is Iterable<*> -> JsonArray(v.map { toJson(it) })
    else -> JsonPrimitive(v.toString())
}

/**
 * The MailDaemon API. Signed in with the session cookie the server sets,
 * which [AppStore] keeps encrypted. Every request says it comes from the
 * app, so sign-ins last the app session lifetime.
 */
class Api(private val store: AppStore) {
    /** Called when the server says the session is gone. */
    var onSignedOut: () -> Unit = {}

    private val jar = object : CookieJar {
        override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
            for (c in cookies) {
                if (c.name != SESSION_COOKIE || url.host != baseUrl()?.host) continue
                store.session = if (c.value.isEmpty() || c.expiresAt < System.currentTimeMillis()) null else c.value
            }
        }

        override fun loadForRequest(url: HttpUrl): List<Cookie> {
            val base = baseUrl() ?: return emptyList()
            val value = store.session ?: return emptyList()
            if (url.host != base.host || url.port != base.port) return emptyList()
            return listOf(Cookie.Builder().name(SESSION_COOKIE).value(value).hostOnlyDomain(base.host).path("/").build())
        }
    }

    private val client: OkHttpClient = OkHttpClient.Builder()
        .cookieJar(jar)
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(60, TimeUnit.SECONDS)
        .writeTimeout(60, TimeUnit.SECONDS)
        .followRedirects(false)
        .followSslRedirects(false)
        // The app talks to the MailDaemon server chosen at setup and to
        // nothing else: every request on the wire is checked, so no code
        // path (redirects included) can reach another host.
        .addNetworkInterceptor { chain ->
            val url = chain.request().url
            val base = baseUrl()
            if (base == null || url.scheme != base.scheme || url.host != base.host || url.port != base.port) {
                throw IOException("Blocked: the app only connects to your MailDaemon server.")
            }
            chain.proceed(chain.request())
        }
        .addInterceptor { chain ->
            chain.proceed(
                chain.request().newBuilder()
                    .header("X-MailDaemon-App", "android/" + BuildConfig.VERSION_NAME)
                    .header("Accept", "application/json")
                    .build(),
            )
        }
        .build()

    /** For answers the AI writes slowly. */
    private val slowClient = client.newBuilder().readTimeout(10, TimeUnit.MINUTES).build()

    fun baseUrl(): HttpUrl? = store.serverUrl.toHttpUrlOrNull()

    fun url(path: String): String = store.serverUrl.trimEnd('/') + "/api/v1" + path

    val sessionCookie: String? get() = store.session

    // ---- requests ----

    suspend fun raw(method: String, path: String, body: String? = null, slow: Boolean = false): String =
        withContext(Dispatchers.IO) {
            val req = Request.Builder().url(url(path)).method(
                method,
                body?.toRequestBody(JSON_TYPE) ?: if (method == "GET" || method == "DELETE") null else "".toRequestBody(JSON_TYPE),
            ).build()
            val resp = try {
                (if (slow) slowClient else client).newCall(req).execute()
            } catch (e: IOException) {
                throw ApiException(Problem(status = 0, detail = "Cannot reach the server. Check your connection. (${e.message})"))
            }
            resp.use { check(it) }
        }

    private fun check(resp: Response): String {
        val text = resp.body.string()
        if (resp.isSuccessful) return text
        val p = try {
            json.decodeFromString(Problem.serializer(), text)
        } catch (e: Exception) {
            Problem(status = resp.code, detail = "The request failed (HTTP ${resp.code}).")
        }.let { if (it.status == 0) it.copy(status = resp.code) else it }
        if (p.code == "unauthenticated") {
            store.session = null
            onSignedOut()
        }
        throw ApiException(p)
    }

    suspend inline fun <reified T> get(path: String): T = json.decodeFromString(raw("GET", path))

    suspend inline fun <reified T> send(method: String, path: String, body: JsonElement? = null, slow: Boolean = false): T {
        val text = raw(method, path, body?.toString(), slow)
        return json.decodeFromString(text.ifBlank { "{}" })
    }

    suspend fun call(method: String, path: String, body: JsonElement? = null) {
        raw(method, path, body?.toString())
    }

    /**
     * Posts a request the server answers as a stream of JSON lines, calling
     * onText with the text so far, and returns the final "done" event.
     */
    suspend fun stream(path: String, body: JsonObject, onText: (String, Boolean) -> Unit, onStatus: (String) -> Unit = {}): JsonObject =
        withContext(Dispatchers.IO) {
            val withStream = JsonObject(body + ("stream" to JsonPrimitive(true)))
            val req = Request.Builder().url(url(path)).post(withStream.toString().toRequestBody(JSON_TYPE)).build()
            val resp = try {
                slowClient.newCall(req).execute()
            } catch (e: IOException) {
                throw ApiException(Problem(status = 0, detail = "Cannot reach the server. Check your connection."))
            }
            resp.use { r ->
                if (!r.isSuccessful || r.header("Content-Type")?.startsWith("application/x-ndjson") != true) check(r)
                val source = r.body.source()
                val text = StringBuilder()
                var done: JsonObject? = null
                while (done == null) {
                    val line = try {
                        source.readUtf8Line()
                    } catch (e: IOException) {
                        throw ApiException(Problem(detail = "The connection was lost while the answer was being written. Try again."))
                    } ?: throw ApiException(Problem(detail = "The answer ended unexpectedly. Try again."))
                    if (line.isBlank()) continue
                    val obj = json.parseToJsonElement(line) as? JsonObject ?: continue
                    val ev = json.decodeFromJsonElement(StreamEvent.serializer(), obj)
                    when (ev.type) {
                        "delta" -> {
                            text.append(ev.text)
                            onText(text.toString(), false)
                        }
                        "thinking" -> if (text.isEmpty()) onText("", true)
                        "status" -> onStatus(ev.text)
                        "error" -> throw ApiException(Problem(status = 502, title = ev.title, detail = ev.detail))
                        "done" -> done = obj
                    }
                }
                done!!
            }
        }

    /** Downloads a part into the app's cache, for viewing or sharing. */
    suspend fun download(path: String, into: File): File = withContext(Dispatchers.IO) {
        val req = Request.Builder().url(url(path)).get().build()
        val resp = try {
            client.newCall(req).execute()
        } catch (e: IOException) {
            throw ApiException(Problem(status = 0, detail = "Cannot reach the server. Check your connection."))
        }
        resp.use { r ->
            if (!r.isSuccessful) check(r)
            into.parentFile?.mkdirs()
            into.outputStream().use { out -> r.body.byteStream().copyTo(out) }
        }
        into
    }

    suspend fun bytes(path: String): ByteArray = withContext(Dispatchers.IO) {
        val req = Request.Builder().url(url(path)).get().build()
        val resp = try {
            client.newCall(req).execute()
        } catch (e: IOException) {
            throw ApiException(Problem(status = 0, detail = "Cannot reach the server. Check your connection."))
        }
        resp.use { r ->
            if (!r.isSuccessful) check(r)
            r.body.bytes()
        }
    }

    companion object {
        const val SESSION_COOKIE = "md_session"
        val JSON_TYPE = "application/json".toMediaType()
    }
}
