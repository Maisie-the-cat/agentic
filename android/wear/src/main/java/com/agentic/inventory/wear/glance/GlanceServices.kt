package com.agentic.inventory.wear.glance

import android.app.PendingIntent
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import androidx.wear.protolayout.ActionBuilders
import androidx.wear.protolayout.ColorBuilders
import androidx.wear.protolayout.DimensionBuilders
import androidx.wear.protolayout.LayoutElementBuilders
import androidx.wear.protolayout.ModifiersBuilders
import androidx.wear.protolayout.ResourceBuilders
import androidx.wear.protolayout.TimelineBuilders
import androidx.wear.tiles.RequestBuilders
import androidx.wear.tiles.TileBuilders
import androidx.wear.tiles.TileService
import androidx.wear.watchface.complications.data.ComplicationData
import androidx.wear.watchface.complications.data.ComplicationType
import androidx.wear.watchface.complications.data.LongTextComplicationData
import androidx.wear.watchface.complications.data.PlainComplicationText
import androidx.wear.watchface.complications.data.ShortTextComplicationData
import androidx.wear.watchface.complications.datasource.ComplicationDataSourceService
import androidx.wear.watchface.complications.datasource.ComplicationDataSourceUpdateRequester
import androidx.wear.watchface.complications.datasource.ComplicationRequest
import com.agentic.inventory.wear.GlanceSnapshot
import com.agentic.inventory.wear.MainActivity
import com.agentic.inventory.wear.data.SnapshotStore
import com.agentic.inventory.wear.dueLabel
import com.agentic.inventory.wear.data.LoanDto
import com.google.common.util.concurrent.ListenableFuture
import java.time.LocalDate
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit

/**
 * Already-completed [ListenableFuture] for tile requests, which
 * are answered synchronously from the snapshot. (Guava's Futures
 * helper is not on this module's compile classpath, and a whole
 * Guava dependency for one call is not worth it on a watch.)
 */
private class ImmediateFuture<T>(private val value: T) : ListenableFuture<T> {
    override fun addListener(listener: Runnable, executor: Executor) {
        executor.execute(listener)
    }
    override fun cancel(mayInterruptIfRunning: Boolean): Boolean = false
    override fun isCancelled(): Boolean = false
    override fun isDone(): Boolean = true
    override fun get(): T = value
    override fun get(timeout: Long, unit: TimeUnit): T = value
}

/**
 * Glance surfaces: a Tile and a watch-face complication, both fed
 * from the last-known [GlanceSnapshot] (written by the app/worker
 * after each successful fetch). Neither does network I/O itself —
 * tile/complication requests must return fast, and the server may
 * be unreachable from the watch's current network anyway. Staleness
 * is bounded by the hourly update period plus an explicit refresh
 * request after every fetch.
 */

private const val RESOURCES_VERSION = "1"
private const val TILE_FRESHNESS_MILLIS = 60L * 60 * 1000

/** Ask the system to re-render the tile and complication now. */
fun requestGlanceUpdate(context: Context) {
    runCatching {
        TileService.getUpdater(context)
            .requestUpdate(AgenticTileService::class.java)
    }
    runCatching {
        ComplicationDataSourceUpdateRequester.create(
            context,
            ComponentName(context, LoansComplicationService::class.java),
        ).requestUpdateAll()
    }
}

class AgenticTileService : TileService() {

    override fun onTileRequest(
        requestParams: RequestBuilders.TileRequest,
    ): ListenableFuture<TileBuilders.Tile> {
        val snapshot = SnapshotStore.load(this)
        val tile = TileBuilders.Tile.Builder()
            .setResourcesVersion(RESOURCES_VERSION)
            .setFreshnessIntervalMillis(TILE_FRESHNESS_MILLIS)
            .setTileTimeline(
                TimelineBuilders.Timeline.fromLayoutElement(
                    tileLayout(snapshot, LocalDate.now())
                )
            )
            .build()
        return ImmediateFuture(tile)
    }

    override fun onTileResourcesRequest(
        requestParams: RequestBuilders.ResourcesRequest,
    ): ListenableFuture<ResourceBuilders.Resources> =
        ImmediateFuture(
            ResourceBuilders.Resources.Builder()
                .setVersion(RESOURCES_VERSION)
                .build()
        )

    private fun tileLayout(
        snapshot: GlanceSnapshot,
        today: LocalDate,
    ): LayoutElementBuilders.LayoutElement {
        val lines = mutableListOf<Pair<String, Int>>()
        if (!snapshot.configured) {
            lines += "Agentic" to 20
            lines += "Tap to set up" to 14
            lines += "your server" to 14
        } else {
            lines += "${snapshot.totalItems} items" to 20
            lines += snapshot.complicationShortText() to 16
            if (snapshot.nextDueTitle.isNotBlank()) {
                val label = dueLabel(
                    LoanDto(
                        id = 0, itemId = 0,
                        borrower = snapshot.nextDueBorrower,
                        dueAt = snapshot.nextDueDate,
                        itemTitle = snapshot.nextDueTitle,
                    ),
                    today,
                )
                lines += snapshot.nextDueTitle to 14
                if (label.isNotBlank()) lines += label to 14
            }
        }

        val column = LayoutElementBuilders.Column.Builder()
            .setHorizontalAlignment(LayoutElementBuilders.HORIZONTAL_ALIGN_CENTER)
        lines.forEachIndexed { index, (text, sizeSp) ->
            if (index > 0) {
                column.addContent(
                    LayoutElementBuilders.Spacer.Builder()
                        .setHeight(DimensionBuilders.dp(4f))
                        .build()
                )
            }
            column.addContent(
                LayoutElementBuilders.Text.Builder()
                    .setText(text)
                    .setMaxLines(2)
                    .setFontStyle(
                        LayoutElementBuilders.FontStyle.Builder()
                            .setSize(DimensionBuilders.sp(sizeSp.toFloat()))
                            .setColor(ColorBuilders.argb(0xFFF7F2E9.toInt()))
                            .build()
                    )
                    .build()
            )
        }

        return LayoutElementBuilders.Box.Builder()
            .setWidth(DimensionBuilders.expand())
            .setHeight(DimensionBuilders.expand())
            .setHorizontalAlignment(LayoutElementBuilders.HORIZONTAL_ALIGN_CENTER)
            .setVerticalAlignment(LayoutElementBuilders.VERTICAL_ALIGN_CENTER)
            .setModifiers(
                ModifiersBuilders.Modifiers.Builder()
                    .setBackground(
                        ModifiersBuilders.Background.Builder()
                            .setColor(ColorBuilders.argb(0xFF175E63.toInt()))
                            .setCorner(
                                ModifiersBuilders.Corner.Builder()
                                    .setRadius(DimensionBuilders.dp(24f))
                                    .build()
                            )
                            .build()
                    )
                    .setClickable(
                        ModifiersBuilders.Clickable.Builder()
                            .setId("open_agentic")
                            .setOnClick(
                                ActionBuilders.LaunchAction.Builder()
                                    .setAndroidActivity(
                                        ActionBuilders.AndroidActivity.Builder()
                                            .setPackageName(packageName)
                                            .setClassName(MainActivity::class.java.name)
                                            .build()
                                    )
                                    .build()
                            )
                            .build()
                    )
                    .build()
            )
            .addContent(column.build())
            .build()
    }
}

class LoansComplicationService : ComplicationDataSourceService() {

    override fun onComplicationRequest(
        request: ComplicationRequest,
        listener: ComplicationRequestListener,
    ) {
        listener.onComplicationData(
            complicationData(
                request.complicationType,
                SnapshotStore.load(this),
                LocalDate.now(),
            )
        )
    }

    override fun getPreviewData(type: ComplicationType): ComplicationData =
        complicationData(
            type,
            GlanceSnapshot(
                configured = true,
                totalItems = 128,
                activeLoans = 3,
                overdueCount = 1,
                nextDueTitle = "Dune",
                nextDueDate = LocalDate.now().toString(),
            ),
            LocalDate.now(),
        )

    private fun complicationData(
        type: ComplicationType,
        snapshot: GlanceSnapshot,
        today: LocalDate,
    ): ComplicationData {
        val tapIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or
                    Intent.FLAG_ACTIVITY_CLEAR_TOP
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        return when (type) {
            ComplicationType.LONG_TEXT -> LongTextComplicationData.Builder(
                text = PlainComplicationText.Builder(
                    snapshot.complicationLongText(today)
                ).build(),
                contentDescription = PlainComplicationText.Builder(
                    snapshot.complicationLongText(today)
                ).build(),
            ).setTapAction(tapIntent).build()
            else -> ShortTextComplicationData.Builder(
                text = PlainComplicationText.Builder(
                    snapshot.complicationShortText()
                ).build(),
                contentDescription = PlainComplicationText.Builder(
                    snapshot.complicationLongText(today)
                ).build(),
            ).setTitle(
                PlainComplicationText.Builder("Agentic").build()
            ).setTapAction(tapIntent).build()
        }
    }
}
