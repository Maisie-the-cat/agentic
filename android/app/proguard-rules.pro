# kotlinx.serialization + Retrofit keep rules (release minification is off by
# default in build.gradle.kts; these are here for when it is turned on).
-keepattributes Signature, InnerClasses, EnclosingMethod
-keepattributes RuntimeVisibleAnnotations, RuntimeVisibleParameterAnnotations
-keepclassmembers,allowshrinking,allowobfuscation class * {
    @kotlinx.serialization.SerialName <fields>;
}
-keep,includedescriptorclasses class com.agentic.inventory.**$$serializer { *; }
-keepclassmembers class com.agentic.inventory.** {
    *** Companion;
}
-keepclasseswithmembers class com.agentic.inventory.** {
    kotlinx.serialization.KSerializer serializer(...);
}
-dontwarn okhttp3.**
-dontwarn retrofit2.**
