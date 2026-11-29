export type ImagesProtocol = 'preserve' | 'openai-images'

export function supportsImagesProtocol(clientType: string | undefined): boolean {
  return clientType === 'openai-completions' || clientType === 'openai-responses'
}

export function storedImagesConfig(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : undefined
}

type ImageFields = { images_protocol?: ImagesProtocol, images_edits?: boolean }

export function readImageFields(images: Record<string, unknown> | undefined): ImageFields {
  return {
    images_protocol: images?.protocol === 'openai-images' ? 'openai-images' : 'preserve',
    images_edits: images?.edits === true,
  }
}

export function imageFieldSnapshot(value: ImageFields) {
  return { images_protocol: value.images_protocol, images_edits: value.images_edits === true }
}

export function writeImageFields(config: Record<string, unknown>, images: Record<string, unknown> | undefined, value: ImageFields & { client_type?: string }) {
  // Provider config is shallow-merged. Retain sibling image policies and
  // write only explicit protocol/reference changes; never round-trip a key.
  const referencesChanged = (value.images_edits === true) !== (images?.edits === true)
  if (supportsImagesProtocol(value.client_type) && value.images_protocol === 'openai-images'
    && (images?.protocol !== 'openai-images' || referencesChanged)) {
    config.images_api = {
      ...images,
      protocol: 'openai-images',
      ...(referencesChanged ? { edits: value.images_edits === true } : {}),
    }
  }
}
