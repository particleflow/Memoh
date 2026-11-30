<template>
  <Teleport :to="teleportTo">
    <Transition
      name="lightbox"
      @enter="enterFromThumbnail"
      @after-enter="imageEntered"
      @before-leave="leaveToThumbnail"
      @after-leave="resetImageInteraction"
    >
      <div
        v-if="isOpen && (!currentItem?.original || !!harmonyImageSrc || unavailableSources.has(currentItem.src))"
        class="fixed inset-0 z-(--z-top) flex items-center justify-center"
        :class="overlayClass"
        role="dialog"
        data-keyboard-scope="mediaLightbox"
        aria-modal="true"
        :aria-label="currentItem?.name ? `Media preview: ${currentItem.name}` : 'Media preview'"
        tabindex="-1"
        @click.self="close"
      >
        <!-- Close. 这三个圆形控制钮不走 Button shape="circle":它们是悬浮在
             媒体遮罩上的浮层按钮,墨色随 appearance(dark=白系/frost=前景系)
             切换,Button 的 variant 体系没有这一档;rounded-full 几何与
             circle 令牌一致,只是 chrome 关系不同,留在本地。 -->
        <button
          ref="closeButtonRef"
          type="button"
          class="absolute right-4 top-4 z-(--z-raised) rounded-full p-2 transition-colors"
          :class="controlClass"
          aria-label="Close"
          @click="close"
        >
          <X
            class="size-6"
          />
        </button>

        <!-- Prev -->
        <button
          v-if="items.length > 1"
          type="button"
          class="absolute left-4 top-1/2 -translate-y-1/2 z-(--z-raised) rounded-full p-3 transition-colors"
          :class="controlClass"
          aria-label="Previous"
          @click.stop="prev"
        >
          <ChevronLeft
            class="size-6"
          />
        </button>

        <!-- Next -->
        <button
          v-if="items.length > 1"
          type="button"
          class="absolute right-4 top-1/2 -translate-y-1/2 z-(--z-raised) rounded-full p-3 transition-colors"
          :class="controlClass"
          aria-label="Next"
          @click.stop="next"
        >
          <ChevronRight
            class="size-6"
          />
        </button>

        <!-- Media content: clicking the image (or the surrounding gap) closes;
             only the video keeps its own click so the controls stay usable. -->
        <div
          class="lightbox-media max-w-[90vw] max-h-[90vh] flex items-center justify-center"
          @click.self="close"
        >
          <p
            v-if="currentItem && unavailableSources.has(currentItem.src)"
            role="status"
            :class="counterClass"
          >
            {{ t('chat.attachmentUnavailable') }}
          </p>
          <img
            v-else-if="currentItem?.type === 'image'"
            :src="currentItem.original ? harmonyImageSrc || undefined : currentItem.src"
            :alt="currentItem.name || 'image'"
            class="max-w-full max-h-[90vh] object-contain select-none cursor-zoom-out"
            draggable="false"
            @load="fitImage($event.currentTarget)"
            @pointerdown="imagePointerDown"
            @pointermove="imagePointerMove"
            @pointerup="imagePointerUp"
            @pointercancel="imagePointerCancelled"
            @lostpointercapture="imagePointerCancelled"
            @contextmenu="imageContextMenu"
            @click="imageClick"
            @error="handleMediaError"
          >
          <video
            v-else-if="currentItem?.type === 'video'"
            :src="currentItem.src"
            controls
            class="max-w-full max-h-[90vh] object-contain"
            @click.stop
          />
        </div>

        <!-- Counter -->
        <div
          v-if="items.length > 1"
          class="absolute bottom-4 left-1/2 -translate-x-1/2 px-3 py-1 rounded-full text-xs"
          :class="counterClass"
        >
          {{ (openIndex ?? 0) + 1 }} / {{ items.length }}
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, watch, watchEffect, nextTick, reactive, ref, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import { X, ChevronLeft, ChevronRight } from 'lucide-vue-next'
import { useKeyboardCommand } from '@/composables/useKeyboardCommand'
import { appKeyboardCommands } from '@/lib/keyboard-commands'

export interface MediaGalleryItem {
  src: string
  original?: () => Promise<Blob>
  type: 'image' | 'video'
  name?: string
}

const props = withDefaults(defineProps<{
  items: MediaGalleryItem[]
  openIndex: number | null
  origin?: HTMLElement | null
  // 'dark' is the classic media viewer (sent images). 'frost' is a light,
  // blurred glass scrim for previewing attachments before they're sent.
  appearance?: 'dark' | 'frost'
  // A native dialog host must keep overlays inside its top layer.
  teleportTo?: string | HTMLElement
}>(), {
  appearance: 'dark',
  teleportTo: 'body',
})

const overlayClass = computed(() =>
  props.appearance === 'frost' ? 'bg-background/80 backdrop-blur-xl' : 'bg-black/90',
)
const controlClass = computed(() =>
  props.appearance === 'frost'
    ? 'text-foreground/60 hover:bg-foreground/10 hover:text-foreground'
    : 'text-white/80 hover:bg-white/10 hover:text-white',
)
const counterClass = computed(() =>
  props.appearance === 'frost' ? 'bg-foreground/10 text-foreground' : 'bg-black/50 text-white/90',
)

const emit = defineEmits<{
  'update:openIndex': [value: number | null]
}>()

const { t } = useI18n()
const unavailableSources = reactive(new Set<string>())

function handleMediaError(event: Event) {
  const src = (event.currentTarget as HTMLMediaElement | HTMLImageElement).getAttribute('src')
  if (src && currentItem.value) unavailableSources.add(currentItem.value.src)
}

const isOpen = computed(() => props.openIndex !== null && props.items.length > 0)
const closeButtonRef = ref<HTMLButtonElement | null>(null)
let previousFocusedElement: HTMLElement | null = null

const currentItem = computed(() => {
  const idx = props.openIndex
  if (idx === null || idx < 0 || idx >= props.items.length) return null
  return props.items[idx] ?? null
})

const harmonyImageSrc = ref('')
let motionOrigin: HTMLElement | null = null
let motionSource = ''

function fitImage(target: EventTarget | null, thumbnail?: HTMLImageElement | null) {
  if (!(target instanceof HTMLImageElement)) return
  const source = target.naturalWidth && target.naturalHeight ? target : thumbnail
  if (source?.naturalWidth && source.naturalHeight) {
    target.style.setProperty('--lightbox-ratio', String(source.naturalWidth / source.naturalHeight))
  }
}

function thumbnailTransform(element: Element) {
  const dialog = element as HTMLElement
  dialog.style.setProperty('--lightbox-from-transform', 'none')
  dialog.style.setProperty('--lightbox-from-clip', 'inset(0px)')
  const image = dialog.querySelector<HTMLImageElement>('.lightbox-media img')
  const thumbnail = motionOrigin instanceof HTMLImageElement ? motionOrigin : motionOrigin?.querySelector('img')
  if (!image) return
  fitImage(image, thumbnail)
  if (!thumbnail?.isConnected) return
  const start = thumbnail.getBoundingClientRect()
  const end = image.parentElement!.getBoundingClientRect()
  if (!start.width || !start.height || !end.width || !end.height) return
  const scale = Math.max(start.width / end.width, start.height / end.height)
  const x = start.x + start.width / 2 - end.x - end.width / 2
  const y = start.y + start.height / 2 - end.y - end.height / 2
  const vertical = Math.max(0, (end.height - start.height / scale) / 2)
  const horizontal = Math.max(0, (end.width - start.width / scale) / 2)
  const radius = Number.parseFloat(getComputedStyle(thumbnail.parentElement ?? thumbnail).borderTopLeftRadius) || 0
  dialog.style.setProperty('--lightbox-from-transform', `translate(${x}px, ${y}px) scale(${scale})`)
  dialog.style.setProperty('--lightbox-from-clip', `inset(${vertical}px ${horizontal}px round ${radius / scale}px)`)
}

function enterFromThumbnail(element: Element) {
  resetImageInteraction()
  imageMotionActive = true
  motionOrigin = props.origin ?? null
  motionSource = currentItem.value?.src ?? ''
  thumbnailTransform(element)
  const image = element.querySelector<HTMLImageElement>('.lightbox-media img')
  if (!image) return
  // Establish the measured first state before Vue removes its enter-from class.
  image.style.transition = 'none'
  image.style.transform = (element as HTMLElement).style.getPropertyValue('--lightbox-from-transform')
  image.style.clipPath = (element as HTMLElement).style.getPropertyValue('--lightbox-from-clip')
  void image.getBoundingClientRect()
  image.style.removeProperty('transition')
  image.style.removeProperty('transform')
  image.style.removeProperty('clip-path')
}

function leaveToThumbnail(element: Element) {
  beginImageLeave(element)
  thumbnailTransform(element)
}

// Polling can replace the item object without changing its scoped media URL.
// Keep the verified Blob while that identity and its original-reader mode match.
watch([() => currentItem.value?.src, () => !!currentItem.value?.original], (_identity, _previous, onCleanup) => {
  const item = currentItem.value
  if (item && item.src !== motionSource) motionOrigin = null
  let active = true
  let url = ''
  harmonyImageSrc.value = ''
  if (item?.type === 'image' && item.original && !unavailableSources.has(item.src)) {
    void item.original().then(async (blob) => {
      if (!active) return
      url = URL.createObjectURL(blob)
      const decoded = new Image()
      decoded.src = url
      await decoded.decode()
      if (active) harmonyImageSrc.value = url
    }).catch(() => { if (active) unavailableSources.add(item.src) })
  }
  onCleanup(() => { active = false; if (url) URL.revokeObjectURL(url) })
}, { immediate: true })

type ImagePoint = { x: number; y: number }
type ImagePose = ImagePoint & { scale: number }
type ImageBounds = { width: number; height: number; center: ImagePoint; viewportWidth: number; viewportHeight: number }

const imagePointers = new Map<number, ImagePoint>()
let interactionImage: HTMLImageElement | null = null
let imagePose: ImagePose = { scale: 1, x: 0, y: 0 }
let imageBounds: ImageBounds | null = null
let imageAnchor: { points: ImagePoint[]; pose: ImagePose } | null = null
let imageClickConsumed = false
let imageMotionActive = false

function boundImagePose(pose: ImagePose, bounds: ImageBounds): ImagePose {
  const scale = Math.max(1, pose.scale)
  const xLimit = Math.max(0, (bounds.width * scale - bounds.viewportWidth) / 2)
  const yLimit = Math.max(0, (bounds.height * scale - bounds.viewportHeight) / 2)
  return { scale, x: Math.max(-xLimit, Math.min(xLimit, pose.x)), y: Math.max(-yLimit, Math.min(yLimit, pose.y)) }
}

function projectImagePose(points: ImagePoint[], anchor: { points: ImagePoint[]; pose: ImagePose }, bounds: ImageBounds): ImagePose {
  const first = points[0]
  const start = anchor.points[0]
  if (!first || !start) return anchor.pose
  if (points[1] && anchor.points[1]) {
    const second = points[1]
    const startSecond = anchor.points[1]
    const distance = Math.hypot(second.x - first.x, second.y - first.y)
    const startDistance = Math.hypot(startSecond.x - start.x, startSecond.y - start.y)
    if (!startDistance) return anchor.pose
    const scale = Math.max(1, anchor.pose.scale * distance / startDistance)
    const startX = (start.x + startSecond.x) / 2 - bounds.center.x
    const startY = (start.y + startSecond.y) / 2 - bounds.center.y
    return boundImagePose({ scale,
      x: (first.x + second.x) / 2 - bounds.center.x - (startX - anchor.pose.x) * scale / anchor.pose.scale,
      y: (first.y + second.y) / 2 - bounds.center.y - (startY - anchor.pose.y) * scale / anchor.pose.scale,
    }, bounds)
  }
  return boundImagePose({ scale: anchor.pose.scale,
    x: anchor.pose.x + first.x - start.x, y: anchor.pose.y + first.y - start.y,
  }, bounds)
}

function clearImagePointers() {
  const ids = [...imagePointers.keys()]
  imagePointers.clear()
  imageAnchor = null
  for (const id of ids) {
    if (interactionImage?.hasPointerCapture(id)) interactionImage.releasePointerCapture(id)
  }
}

function resetImageInteraction() {
  clearImagePointers()
  interactionImage?.style.removeProperty('transform')
  interactionImage?.style.removeProperty('transition')
  interactionImage = null
  imageBounds = null
  imagePose = { scale: 1, x: 0, y: 0 }
  imageClickConsumed = false
  imageMotionActive = false
}

function rebaseImageGesture() {
  const image = interactionImage
  const dialog = image?.closest<HTMLElement>('[role="dialog"]')
  if (!image || !dialog || imageMotionActive || !imagePointers.size) return
  const rect = image.getBoundingClientRect()
  const viewport = dialog.getBoundingClientRect()
  if (!rect.width || !rect.height || !viewport.width || !viewport.height) return
  imageBounds = { width: rect.width / imagePose.scale, height: rect.height / imagePose.scale,
    center: { x: rect.left + rect.width / 2 - imagePose.x, y: rect.top + rect.height / 2 - imagePose.y },
    viewportWidth: viewport.width, viewportHeight: viewport.height }
  imageAnchor = { points: [...imagePointers.values()].slice(0, 2), pose: { ...imagePose } }
  // Only the actual image transform changes during direct manipulation.
  image.style.transition = 'none'
}

function imagePointerDown(event: PointerEvent) {
  if (event.pointerType !== 'touch' || !(event.currentTarget instanceof HTMLImageElement)) return
  if (!imagePointers.size) imageClickConsumed = false
  interactionImage = event.currentTarget
  imagePointers.set(event.pointerId, { x: event.clientX, y: event.clientY })
  interactionImage.setPointerCapture(event.pointerId)
  if (imagePointers.size > 1) imageClickConsumed = true
  rebaseImageGesture()
}

function imagePointerMove(event: PointerEvent) {
  if (!imagePointers.has(event.pointerId)) return
  imagePointers.set(event.pointerId, { x: event.clientX, y: event.clientY })
  if (imageMotionActive) return
  if (!imageAnchor || !imageBounds) { rebaseImageGesture(); return }
  // Coincident fingers have no scale baseline; establish one without a jump.
  const first = imageAnchor.points[0]
  const second = imageAnchor.points[1]
  if (first && second && first.x === second.x && first.y === second.y) {
    rebaseImageGesture()
    return
  }
  const next = projectImagePose([...imagePointers.values()].slice(0, 2), imageAnchor, imageBounds)
  if (next.scale === imagePose.scale && next.x === imagePose.x && next.y === imagePose.y) return
  imageClickConsumed = true
  imagePose = next
  interactionImage!.style.transform = `translate(${imagePose.x}px, ${imagePose.y}px) scale(${imagePose.scale})`
}

function imagePointerUp(event: PointerEvent) {
  if (!imagePointers.delete(event.pointerId)) return
  if (interactionImage?.hasPointerCapture(event.pointerId)) interactionImage.releasePointerCapture(event.pointerId)
  imageAnchor = null
  rebaseImageGesture()
}

function imagePointerCancelled(event: PointerEvent) {
  if (!imagePointers.has(event.pointerId)) return
  imageClickConsumed = true
  imagePointerUp(event)
}

function imageContextMenu() {
  // Observe only. ArkWeb's existing authenticated system sheet remains in charge.
  imageClickConsumed = true
  clearImagePointers()
}

function imageClick(event: MouseEvent) {
  if (imageClickConsumed) { event.preventDefault(); event.stopPropagation(); return }
  close()
}

function imageEntered() {
  imageMotionActive = false
  // Touches begun during the thumbnail transition start from its settled pose.
  rebaseImageGesture()
}

function beginImageLeave(element: Element) {
  imageMotionActive = true
  const dialog = element as HTMLElement
  const image = element.querySelector<HTMLImageElement>('.lightbox-media img')
  if (image) {
    // Vue's leave-from class keeps this exact pose until the return transition.
    dialog.style.setProperty('--lightbox-close-from-transform', getComputedStyle(image).transform)
    image.style.removeProperty('transform')
    image.style.removeProperty('transition')
  }
  clearImagePointers()
}

watch(() => [props.openIndex, currentItem.value?.src], () => {
  if (!isOpen.value) return // Keep the closing pose until Vue's after-leave.
  const hadPointers = imagePointers.size > 0
  resetImageInteraction()
  imageClickConsumed = hadPointers
})
onBeforeUnmount(resetImageInteraction)

function close() {
  emit('update:openIndex', null)
}

function prev() {
  if (props.openIndex === null) return
  const idx = props.openIndex <= 0 ? props.items.length - 1 : props.openIndex - 1
  emit('update:openIndex', idx)
}

function next() {
  if (props.openIndex === null) return
  const idx = props.openIndex >= props.items.length - 1 ? 0 : props.openIndex + 1
  emit('update:openIndex', idx)
}

watchEffect(() => {
  if (isOpen.value && (!currentItem.value?.original || harmonyImageSrc.value || unavailableSources.has(currentItem.value.src))) {
    previousFocusedElement = document.activeElement instanceof HTMLElement ? document.activeElement : null
    nextTick(() => {
      closeButtonRef.value?.focus()
    })
  } else {
    previousFocusedElement?.focus()
    previousFocusedElement = null
  }
})

// Scoped to "lightbox open": each handler returns false while closed so the
// dispatcher keeps iterating (e.g. lets Escape fall through to a global). When
// the lightbox is open we claim the key, fire the action, and preventDefault.
function claim(action: () => void): boolean {
  if (!isOpen.value) return false
  action()
  return true
}

useKeyboardCommand(appKeyboardCommands.closeMediaLightbox, () => claim(close))
useKeyboardCommand(appKeyboardCommands.mediaLightboxPrev, () => claim(prev))
useKeyboardCommand(appKeyboardCommands.mediaLightboxNext, () => claim(next))
</script>

<style scoped>
.lightbox-enter-active,
.lightbox-leave-active {
  transition: opacity 0.26s cubic-bezier(0.22, 1, 0.36, 1);
}
.lightbox-leave-active { transition-duration: 0.18s; }
.lightbox-enter-from,
.lightbox-leave-to {
  opacity: 0;
}
.lightbox-media img {
  touch-action: none;
  aspect-ratio: var(--lightbox-ratio, auto);
  width: min(90vw, calc(90vh * var(--lightbox-ratio, 1)));
  clip-path: inset(0px);
}
.lightbox-enter-active .lightbox-media img,
.lightbox-leave-active .lightbox-media img {
  transition: transform 0.26s cubic-bezier(0.22, 1, 0.36, 1),
    clip-path 0.26s cubic-bezier(0.22, 1, 0.36, 1);
}
.lightbox-leave-active .lightbox-media img {
  transition-duration: 0.18s;
}
.lightbox-leave-from .lightbox-media img {
  transform: var(--lightbox-close-from-transform, none);
}
.lightbox-enter-from .lightbox-media img,
.lightbox-leave-to .lightbox-media img {
  transform: var(--lightbox-from-transform, none);
  clip-path: var(--lightbox-from-clip, inset(0px));
}
@media (prefers-reduced-motion: reduce) {
  .lightbox-enter-active .lightbox-media img,
  .lightbox-leave-active .lightbox-media img {
    transition: none;
  }
  .lightbox-enter-from .lightbox-media img,
  .lightbox-leave-to .lightbox-media img {
    transform: none;
    clip-path: none;
  }
  .lightbox-enter-active, .lightbox-leave-active { transition-duration: 0.12s; }
}
</style>
