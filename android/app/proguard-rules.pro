# kotlinx.serialization: keep generated serializers of the app's models.
-keepattributes *Annotation*, InnerClasses
-dontnote kotlinx.serialization.**
-keepclassmembers class io.github.abnormisdictum.maildaemon.data.** {
    *** Companion;
    kotlinx.serialization.KSerializer serializer(...);
}
-keep,includedescriptorclasses class io.github.abnormisdictum.maildaemon.data.**$$serializer { *; }

# UnifiedPush connector (Tink is used for Web Push decryption).
-keep class org.unifiedpush.android.connector.** { *; }
-dontwarn com.google.errorprone.annotations.**
-dontwarn javax.annotation.**

# OkHttp
-dontwarn okhttp3.internal.platform.**
-dontwarn org.conscrypt.**
-dontwarn org.bouncycastle.**
-dontwarn org.openjsse.**

# Tink's key downloader (google-http-client) is left out of the app on
# purpose (see build.gradle.kts): the app never downloads anything.
-dontwarn com.google.api.client.**
-dontwarn org.joda.time.**
