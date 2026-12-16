# Readable stack traces matter more than a few KB in a sideloaded app.
-dontobfuscate
# VLC calls into its Java side from native code by name.
-keep class org.videolan.libvlc.** { *; }
# The page calls the bridge's methods by name.
-keepclassmembers class io.github.pranshur.valt.MainActivity$Bridge { @android.webkit.JavascriptInterface <methods>; }
# Google Cast finds its options class by name, from the manifest.
-keep class io.github.pranshur.valt.MainActivity$CastOptions { *; }
