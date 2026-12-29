package com.agentic.inventory.util

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Matrix
import android.media.ExifInterface
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import kotlin.math.max

/**
 * Magic-byte image sniffing (pure, unit-tested). The declared MIME type
 * from a content resolver or a third-party server is not trusted.
 */
object PhotoSniff {
    fun mimeOf(bytes: ByteArray): String? {
        if (bytes.size < 12) return null
        fun u(i: Int) = bytes[i].toInt() and 0xFF
        return when {
            u(0) == 0xFF && u(1) == 0xD8 && u(2) == 0xFF -> "image/jpeg"
            u(0) == 0x89 && u(1) == 0x50 && u(2) == 0x4E && u(3) == 0x47 ->
                "image/png"
            bytes.decodeToString(0, 6) in setOf("GIF87a", "GIF89a") -> "image/gif"
            bytes.decodeToString(0, 4) == "RIFF" &&
                bytes.decodeToString(8, 12) == "WEBP" -> "image/webp"
            isHeif(bytes) -> "image/heic"
            else -> null
        }
    }

    /** ISO-BMFF ftyp box with a HEIC/HEIF brand. */
    fun isHeif(bytes: ByteArray): Boolean {
        if (bytes.size < 12) return false
        if (bytes.decodeToString(4, 8) != "ftyp") return false
        val brand = bytes.decodeToString(8, 12)
        return brand in setOf(
            "heic", "heix", "hevc", "hevx", "heim", "heis",
            "hevm", "hevs", "mif1", "mif2", "msf1", "avif",
        )
    }
}

data class ProcessedPhoto(val bytes: ByteArray, val name: String, val mime: String)

/**
 * Prepare a picked/camera/cover photo for upload:
 *
 * - EXIF (including GPS) is stripped by decoding and re-encoding; the
 *   EXIF orientation is applied to the pixels first so the photo does
 *   not end up sideways. GIFs keep their animation (re-encoding would
 *   kill it) but comment/plain-text/application extensions — which
 *   can carry arbitrary metadata — are stripped block by block; only
 *   the looping extension is kept.
 * - HEIC/HEIF is transcoded to JPEG where the device can decode it
 *   (most Android 10+ devices); where it cannot, the error says so
 *   plainly instead of uploading a type the server rejects.
 * - Anything over the server's 10 MB limit, or simply huge, is
 *   downscaled/recompressed to fit instead of being refused.
 */
object PhotoProcessing {
    const val MAX_UPLOAD_BYTES = 10 * 1024 * 1024
    /** Refuse to even read more than this into memory. */
    const val MAX_READ_BYTES = 64 * 1024 * 1024
    private const val MAX_DIMENSION = 2048
    private const val MAX_DECODE_DIMENSION = 4096

    /** (width, height) scaled to fit [maxDimension], aspect kept. Pure. */
    fun targetDimensions(width: Int, height: Int, maxDimension: Int): Pair<Int, Int> {
        if (width <= 0 || height <= 0) return width to height
        val longest = max(width, height)
        if (longest <= maxDimension) return width to height
        val scale = maxDimension.toFloat() / longest
        return max(1, (width * scale).toInt()) to max(1, (height * scale).toInt())
    }

    fun process(raw: ByteArray): Result<ProcessedPhoto> = runCatching {
        val mime = PhotoSniff.mimeOf(raw)
            ?: error(
                "That file isn't a JPEG, PNG, GIF, WebP or HEIC photo " +
                    "the app can read."
            )
        if (mime == "image/gif") {
            require(raw.size <= MAX_UPLOAD_BYTES) {
                "That GIF is over the server's 10 MB limit and GIFs " +
                    "can't be shrunk without losing animation."
            }
            val stripped = GifMetadata.strip(raw)
                ?: error("That GIF couldn't be read — it may be corrupt.")
            return@runCatching ProcessedPhoto(stripped, "cover.gif", mime)
        }

        val bitmap = decode(raw, mime)
        val oriented = applyOrientation(bitmap, raw)
        val (targetW, targetH) = targetDimensions(
            oriented.width, oriented.height, MAX_DIMENSION,
        )
        var scaled = if (targetW == oriented.width && targetH == oriented.height) {
            oriented
        } else {
            Bitmap.createScaledBitmap(oriented, targetW, targetH, true)
        }

        // PNG with transparency stays PNG (lossless, metadata stripped
        // by the re-encode); everything else becomes JPEG.
        if (mime == "image/png" && scaled.hasAlpha()) {
            val png = encode(scaled, Bitmap.CompressFormat.PNG, 100)
            if (png.size <= MAX_UPLOAD_BYTES) {
                return@runCatching ProcessedPhoto(png, "cover.png", "image/png")
            }
            // Too big as PNG: fall through to JPEG (transparency lost).
        }

        var quality = 90
        while (true) {
            val jpeg = encode(scaled, Bitmap.CompressFormat.JPEG, quality)
            if (jpeg.size <= MAX_UPLOAD_BYTES) {
                return@runCatching ProcessedPhoto(jpeg, "cover.jpg", "image/jpeg")
            }
            if (quality > 55) {
                quality -= 15
            } else {
                // Still too big at low quality: shrink dimensions.
                val w = max(1, (scaled.width * 0.75f).toInt())
                val h = max(1, (scaled.height * 0.75f).toInt())
                check(w > 64 && h > 64) { "That photo couldn't be shrunk to fit." }
                scaled = Bitmap.createScaledBitmap(scaled, w, h, true)
                quality = 85
            }
        }
        @Suppress("UNREACHABLE_CODE")
        error("unreachable")
    }

    /** Power-of-two sample size so the decoded bitmap's longest side
     *  is at most [maxDimension]. Pure; unit-tested. (The previous
     *  condition stopped one doubling early and could decode an
     *  ~8192px bitmap.) */
    fun sampleSizeFor(width: Int, height: Int, maxDimension: Int): Int {
        var sample = 1
        while (max(width, height) / sample > maxDimension) sample *= 2
        return sample
    }

    private fun decode(raw: ByteArray, mime: String): Bitmap {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(raw, 0, raw.size, bounds)
        require(bounds.outWidth > 0 && bounds.outHeight > 0) {
            "That photo couldn't be read — it may be corrupt."
        }
        val sample = sampleSizeFor(
            bounds.outWidth, bounds.outHeight, MAX_DECODE_DIMENSION,
        )
        val options = BitmapFactory.Options().apply { inSampleSize = sample }
        return BitmapFactory.decodeByteArray(raw, 0, raw.size, options)
            ?: error(
                if (mime == "image/heic") {
                    "This phone couldn't decode that HEIC photo. Convert " +
                        "it to JPEG (or set the camera to JPEG) and try again."
                } else {
                    "That photo couldn't be read — it may be corrupt."
                }
            )
    }

    private fun applyOrientation(bitmap: Bitmap, raw: ByteArray): Bitmap {
        val orientation = runCatching {
            ExifInterface(ByteArrayInputStream(raw))
                .getAttributeInt(
                    ExifInterface.TAG_ORIENTATION,
                    ExifInterface.ORIENTATION_NORMAL,
                )
        }.getOrDefault(ExifInterface.ORIENTATION_NORMAL)
        val matrix = Matrix()
        when (orientation) {
            ExifInterface.ORIENTATION_ROTATE_90 -> matrix.postRotate(90f)
            ExifInterface.ORIENTATION_ROTATE_180 -> matrix.postRotate(180f)
            ExifInterface.ORIENTATION_ROTATE_270 -> matrix.postRotate(270f)
            ExifInterface.ORIENTATION_FLIP_HORIZONTAL -> matrix.postScale(-1f, 1f)
            ExifInterface.ORIENTATION_FLIP_VERTICAL -> matrix.postScale(1f, -1f)
            ExifInterface.ORIENTATION_TRANSPOSE -> {
                matrix.postRotate(90f); matrix.postScale(-1f, 1f)
            }
            ExifInterface.ORIENTATION_TRANSVERSE -> {
                matrix.postRotate(270f); matrix.postScale(-1f, 1f)
            }
            else -> return bitmap
        }
        return runCatching {
            Bitmap.createBitmap(bitmap, 0, 0, bitmap.width, bitmap.height, matrix, true)
        }.getOrDefault(bitmap)
    }

    private fun encode(bitmap: Bitmap, format: Bitmap.CompressFormat, quality: Int): ByteArray {
        val out = ByteArrayOutputStream()
        check(bitmap.compress(format, quality, out)) { "Couldn't encode that photo." }
        return out.toByteArray()
    }
}

/**
 * Strip metadata-bearing GIF extensions without touching frames.
 * Pure byte work, unit-tested. Keeps: header, logical screen
 * descriptor, global/local colour tables, graphic control
 * extensions, image descriptors + data, the NETSCAPE2.0/ANIMEXTS
 * looping application extension, and the trailer. Drops comment,
 * plain-text and every other application extension (XMP and friends
 * live there). Returns null on malformed input rather than passing
 * unexamined bytes through.
 */
object GifMetadata {
    fun strip(raw: ByteArray): ByteArray? {
        if (raw.size < 14) return null
        if (raw.decodeToString(0, 6) !in setOf("GIF87a", "GIF89a")) return null
        val out = ByteArrayOutputStream(raw.size)
        var pos = 0
        fun need(n: Int): Boolean = pos + n <= raw.size
        fun copy(n: Int): Boolean {
            if (!need(n)) return false
            out.write(raw, pos, n); pos += n; return true
        }
        fun skip(n: Int): Boolean {
            if (!need(n)) return false
            pos += n; return true
        }
        fun u8(at: Int): Int = raw[at].toInt() and 0xFF
        // Sub-block chain: size byte + that many bytes, ending size 0.
        // Copies or skips the whole chain; false if it runs off the end.
        fun subBlocks(copyIt: Boolean): Boolean {
            while (true) {
                if (!need(1)) return false
                val size = u8(pos)
                if (copyIt) { if (!copy(1 + size)) return false }
                else if (!skip(1 + size)) return false
                if (size == 0) return true
            }
        }
        fun colourTableSize(packed: Int): Int =
            if (packed and 0x80 != 0) 3 * (1 shl ((packed and 0x07) + 1)) else 0

        if (!copy(6)) return null // header
        if (!need(7)) return null
        val packed = u8(pos + 4)
        if (!copy(7)) return null // logical screen descriptor
        if (!copy(colourTableSize(packed))) return null

        while (true) {
            if (!need(1)) return null
            when (u8(pos)) {
                0x3B -> { // trailer
                    out.write(0x3B)
                    return out.toByteArray()
                }
                0x21 -> { // extension
                    if (!need(2)) return null
                    when (u8(pos + 1)) {
                        0xF9 -> { // graphic control: keep verbatim
                            if (!copy(2) || !subBlocks(copyIt = true)) return null
                        }
                        0xFF -> { // application: keep only looping
                            if (!need(3)) return null
                            val blockSize = u8(pos + 2)
                            if (!need(3 + blockSize)) return null
                            val app = raw.decodeToString(
                                pos + 3, pos + 3 + blockSize,
                            )
                            if (app.startsWith("NETSCAPE2.0") ||
                                app.startsWith("ANIMEXTS")
                            ) {
                                if (!copy(3 + blockSize) ||
                                    !subBlocks(copyIt = true)
                                ) return null
                            } else {
                                if (!skip(3 + blockSize) ||
                                    !subBlocks(copyIt = false)
                                ) return null
                            }
                        }
                        // Comment (0xFE), plain text (0x01), anything
                        // else: drop the whole extension.
                        else -> {
                            if (!skip(2) || !subBlocks(copyIt = false)) {
                                return null
                            }
                        }
                    }
                }
                0x2C -> { // image descriptor + data: keep
                    if (!need(10)) return null
                    val imagePacked = u8(pos + 9)
                    if (!copy(10)) return null
                    if (!copy(colourTableSize(imagePacked))) return null
                    if (!copy(1)) return null // LZW minimum code size
                    if (!subBlocks(copyIt = true)) return null
                }
                else -> return null
            }
        }
    }
}
