package io.github.abnormisdictum.maildaemon.data

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * Settings of this installation. The session cookie is kept encrypted with
 * a key in the Android Keystore, which never leaves the device; app data
 * is also excluded from backups (see data_extraction_rules.xml).
 */
class AppStore(context: Context) {
    private val prefs = context.getSharedPreferences("maildaemon", Context.MODE_PRIVATE)

    var serverUrl: String
        get() = prefs.getString("server_url", "") ?: ""
        set(v) = prefs.edit().putString("server_url", v).apply()

    var allowHttp: Boolean
        get() = prefs.getBoolean("allow_http", false)
        set(v) = prefs.edit().putBoolean("allow_http", v).apply()

    var session: String?
        get() = memorySession ?: prefs.getString("session", null)?.let { decrypt(it) }
        set(v) {
            memorySession = null
            val sealed = v?.let { encrypt(it) }
            if (sealed == null) prefs.edit().remove("session").apply()
            else prefs.edit().putString("session", sealed).apply()
        }

    var lastEmail: String
        get() = prefs.getString("last_email", "") ?: ""
        set(v) = prefs.edit().putString("last_email", v).apply()

    /** Notifications: wanted by the user, and the server's id for this phone. */
    var pushWanted: Boolean
        get() = prefs.getBoolean("push_wanted", false)
        set(v) = prefs.edit().putBoolean("push_wanted", v).apply()

    var pushOnlyImportant: Boolean
        get() = prefs.getBoolean("push_only_important", false)
        set(v) = prefs.edit().putBoolean("push_only_important", v).apply()

    var pushDeviceId: String
        get() = prefs.getString("push_device_id", "") ?: ""
        set(v) = prefs.edit().putString("push_device_id", v).apply()

    var pushStatus: String
        get() = prefs.getString("push_status", "") ?: ""
        set(v) = prefs.edit().putString("push_status", v).apply()

    /**
     * The endpoint and keys the distributor gave, as JSON (PushRegistration),
     * so the phone can be registered again after signing in.
     */
    var pushEndpoint: String
        get() = prefs.getString("push_endpoint", "") ?: ""
        set(v) = prefs.edit().putString("push_endpoint", v).apply()

    /** The user turned notifications off: do not set them up by itself. */
    var pushOffByUser: Boolean
        get() = prefs.getBoolean("push_off_by_user", false)
        set(v) = prefs.edit().putBoolean("push_off_by_user", v).apply()

    /** The notification permission was asked for once already. */
    var pushAskedPermission: Boolean
        get() = prefs.getBoolean("push_asked_permission", false)
        set(v) = prefs.edit().putBoolean("push_asked_permission", v).apply()

    /** The organization's gateways, comma-separated, as the server last gave them. */
    var pushGateways: String
        get() = prefs.getString("push_gateways", "") ?: ""
        set(v) = prefs.edit().putString("push_gateways", v).apply()

    /** What the server said about this phone's topic on the gateway. */
    var pushTopicStatus: String
        get() = prefs.getString("push_topic_status", "") ?: ""
        set(v) = prefs.edit().putString("push_topic_status", v).apply()

    var pushTopicNote: String
        get() = prefs.getString("push_topic_note", "") ?: ""
        set(v) = prefs.edit().putString("push_topic_note", v).apply()

    /** A problem with notifications that needs the user, and what fixes it. */
    var pushProblem: String
        get() = prefs.getString("push_problem", "") ?: ""
        set(v) = prefs.edit().putString("push_problem", v).apply()

    var pushFix: String
        get() = prefs.getString("push_fix", "") ?: ""
        set(v) = prefs.edit().putString("push_fix", v).apply()

    /** Accounts whose folders are hidden in the folder list. */
    var collapsedAccounts: Set<String>
        get() = prefs.getStringSet("collapsed_accounts", emptySet())?.toSet() ?: emptySet()
        set(v) = prefs.edit().putStringSet("collapsed_accounts", v).apply()

    /** The message list is grouped by starred and importance; groups folded. */
    var listGrouped: Boolean
        get() = prefs.getBoolean("list_grouped", true)
        set(v) = prefs.edit().putBoolean("list_grouped", v).apply()

    var collapsedGroups: Set<String>
        get() = prefs.getStringSet("collapsed_groups", emptySet())?.toSet() ?: emptySet()
        set(v) = prefs.edit().putStringSet("collapsed_groups", v).apply()

    /** The tags are hidden in the folder list. */
    var tagsCollapsed: Boolean
        get() = prefs.getBoolean("tags_collapsed", false)
        set(v) = prefs.edit().putBoolean("tags_collapsed", v).apply()

    /** Appearance: "system", "light" or "dark"; an accent colour; or the wallpaper's colours. */
    var themeMode: String
        get() = prefs.getString("theme_mode", "system") ?: "system"
        set(v) = prefs.edit().putString("theme_mode", v).apply()

    /** What swiping a message in the list does: "read", "star", "archive", "junk", "delete" or "none". */
    var swipeRight: String
        get() = prefs.getString("swipe_right", "read") ?: "read"
        set(v) = prefs.edit().putString("swipe_right", v).apply()

    var swipeLeft: String
        get() = prefs.getString("swipe_left", "archive") ?: "archive"
        set(v) = prefs.edit().putString("swipe_left", v).apply()

    var accent: String
        get() = prefs.getString("accent", "") ?: ""
        set(v) = prefs.edit().putString("accent", v).apply()

    var wallpaperColors: Boolean
        get() = prefs.getBoolean("wallpaper_colors", true)
        set(v) = prefs.edit().putBoolean("wallpaper_colors", v).apply()

    /** The secret of a single sign-on in progress (see Api.ssoStart). */
    var ssoVerifier: String
        get() = prefs.getString("sso_verifier", "") ?: ""
        set(v) = prefs.edit().putString("sso_verifier", v).apply()

    fun signOut() {
        memorySession = null
        prefs.edit().remove("session").remove("push_device_id").remove("sso_verifier").apply()
    }

    // ---- encryption with a Keystore key ----

    private fun key(): SecretKey {
        val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (ks.getEntry(KEY_ALIAS, null) as? KeyStore.SecretKeyEntry)?.let { return it.secretKey }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
        gen.init(
            KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return gen.generateKey()
    }

    /**
     * The session when the phone's keystore cannot be used (some custom
     * ROMs): kept in memory only, so the user signs in again after a restart.
     */
    @Volatile
    private var memorySession: String? = null

    private fun encrypt(plain: String): String? = try {
        encryptOrThrow(plain)
    } catch (e: Exception) {
        memorySession = plain
        null
    }

    private fun encryptOrThrow(plain: String): String {
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.ENCRYPT_MODE, key())
        val out = c.iv + c.doFinal(plain.toByteArray())
        return Base64.encodeToString(out, Base64.NO_WRAP)
    }

    private fun decrypt(sealed: String): String? = try {
        val raw = Base64.decode(sealed, Base64.NO_WRAP)
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, raw, 0, 12))
        String(c.doFinal(raw, 12, raw.size - 12))
    } catch (e: Exception) {
        null // the key was lost (for example after a device restore): sign in again
    }

    private companion object {
        const val KEY_ALIAS = "maildaemon-session"
    }
}
