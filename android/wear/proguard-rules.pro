# kotlinx.serialization keep rules, mirroring :app.
-keepattributes Signature, InnerClasses, EnclosingMethod
-keepattributes RuntimeVisibleAnnotations, RuntimeVisibleParameterAnnotations
-keepclassmembers,allowshrinking,allowobfuscation class * {
    @kotlinx.serialization.SerialName <fields>;
}
-keep,includedescriptorclasses class com.agentic.inventory.wear.**$$serializer { *; }
-keepclassmembers class com.agentic.inventory.wear.** {
    *** Companion;
}
-keepclasseswithmembers class com.agentic.inventory.wear.** {
    kotlinx.serialization.KSerializer serializer(...);
}
# Tile / complication / Data Layer services are named in the
# manifest, so R8 keeps them; these dontwarns cover optional
# Play-services / WorkManager references on watches without them.
-dontwarn com.google.android.gms.**
-dontwarn androidx.work.**
