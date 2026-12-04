<template>
  <AuthLayout>
    <div class="space-y-6">
      <div class="text-center">
        <h2 class="text-2xl font-bold text-gray-900 dark:text-white">
          授权登录 BestCodex
        </h2>
        <p class="mt-2 text-sm text-gray-500 dark:text-dark-400">
          确认将当前账号登录到本机 BestCodex 桌面客户端
        </p>
      </div>

      <!-- Invalid request -->
      <div
        v-if="!parsed.valid"
        class="space-y-4 rounded-xl border border-red-200 bg-red-50 p-4 text-sm text-red-700 dark:border-red-800/50 dark:bg-red-900/20 dark:text-red-300"
      >
        <p class="font-medium">授权请求无效或参数缺失</p>
        <p>请回到 BestCodex 桌面客户端重新点击「登录」发起授权。</p>
        <router-link to="/dashboard" class="btn btn-secondary w-full text-center">
          返回控制台
        </router-link>
      </div>

      <!-- Approved -->
      <div v-else-if="approved" class="space-y-4">
        <div
          class="rounded-xl border border-emerald-200 bg-emerald-50 p-4 text-sm text-emerald-800 dark:border-emerald-800/50 dark:bg-emerald-900/20 dark:text-emerald-200"
        >
          <p class="font-medium">授权成功，正在自动返回 BestCodex…</p>
          <p class="mt-1 text-xs opacity-90">
            如果客户端已自动完成登录，您可以直接关闭此标签页。
          </p>
        </div>

        <a
          v-if="approved.redirect_url"
          :href="approved.redirect_url"
          class="btn btn-primary block w-full text-center"
        >
          重新跳转回 BestCodex
        </a>

        <div
          class="space-y-2 rounded-xl border border-gray-200 bg-gray-50 p-4 dark:border-dark-700 dark:bg-dark-800/60"
        >
          <p class="text-xs font-medium text-gray-600 dark:text-dark-300">
            未能自动跳回？复制一次性授权码并粘贴到 BestCodex 登录窗口（{{ Math.round(approved.expires_in / 60) }} 分钟内有效）：
          </p>
          <div class="flex items-center gap-2">
            <code
              data-testid="desktop-auth-code"
              class="block flex-1 select-all break-all rounded-lg border border-gray-200 bg-white px-3 py-2 font-mono text-xs text-gray-800 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-100"
            >{{ approved.code }}</code>
            <button
              type="button"
              class="btn btn-secondary shrink-0 px-3 py-2 text-xs"
              @click="copyCode"
            >
              {{ copied ? '已复制' : '复制' }}
            </button>
          </div>
        </div>
      </div>

      <!-- Denied -->
      <div
        v-else-if="denied"
        class="space-y-4 rounded-xl border border-gray-200 bg-gray-50 p-4 text-center text-sm text-gray-600 dark:border-dark-700 dark:bg-dark-800/60 dark:text-dark-300"
      >
        <p class="font-medium text-gray-900 dark:text-white">已取消授权</p>
        <p>您可以关闭此页面并返回 BestCodex。</p>
      </div>

      <!-- Ready to approve -->
      <div v-else class="space-y-5">
        <div
          class="flex items-center justify-between gap-3 rounded-xl border border-gray-200 bg-gray-50 px-4 py-3 dark:border-dark-700 dark:bg-dark-800/60"
        >
          <div class="min-w-0">
            <p class="text-xs text-gray-500 dark:text-dark-400">当前登录账号</p>
            <p class="truncate text-sm font-medium text-gray-900 dark:text-white">
              {{ accountLabel }}
            </p>
          </div>
          <button
            type="button"
            class="shrink-0 text-xs font-medium text-primary-600 hover:text-primary-500 dark:text-primary-400"
            :disabled="submitting"
            @click="switchAccount"
          >
            切换账号
          </button>
        </div>

        <div
          class="rounded-xl border border-gray-200/80 bg-white/60 p-4 text-xs leading-relaxed text-gray-600 dark:border-dark-700 dark:bg-dark-900/40 dark:text-dark-300"
        >
          <p class="font-medium text-gray-800 dark:text-gray-100">授权说明</p>
          <ul class="mt-2 list-disc space-y-1 pl-4">
            <li>读取可用分组并自动为你配置 BestCodex 专属 API Key</li>
            <li>不会向客户端暴露你的登录密码，可随时在控制台撤销会话</li>
          </ul>
        </div>

        <div
          v-if="errorMessage"
          class="rounded-xl border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-800/50 dark:bg-red-900/20 dark:text-red-300"
        >
          {{ errorMessage }}
        </div>

        <div class="space-y-2.5">
          <button
            type="button"
            data-testid="desktop-auth-approve-btn"
            class="btn btn-primary w-full"
            :disabled="submitting"
            @click="handleApprove"
          >
            {{ submitting ? '正在授权…' : '确认授权并回到 BestCodex' }}
          </button>
          <button
            type="button"
            data-testid="desktop-auth-cancel-btn"
            class="btn btn-secondary w-full"
            :disabled="submitting"
            @click="handleDeny"
          >
            取消
          </button>
        </div>
      </div>
    </div>
  </AuthLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AuthLayout } from '@/components/layout'
import { approveDesktopAuth, type DesktopAuthApproveResponse } from '@/api/auth'
import { useAppStore, useAuthStore } from '@/stores'
import {
  buildDesktopDenyRedirectUrl,
  isSafeDesktopCallbackRedirect,
  navigateToDesktopCallback,
  parseDesktopAuthorizeQuery,
} from '@/utils/desktopAuth'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const appStore = useAppStore()

const parsed = computed(() => parseDesktopAuthorizeQuery(route.query))
const submitting = ref(false)
const denied = ref(false)
const copied = ref(false)
const errorMessage = ref('')
const approved = ref<DesktopAuthApproveResponse | null>(null)

const accountLabel = computed(() => {
  const email = authStore.user?.email?.trim()
  const username = authStore.user?.username?.trim()
  if (email && username && username !== email) {
    return `${email} (${username})`
  }
  return email || username || '当前已登录用户'
})

onMounted(() => {
  if (authStore.isAuthenticated && !authStore.user) {
    void authStore.refreshUser().catch(() => undefined)
  }
})

async function handleApprove(): Promise<void> {
  if (!parsed.value.valid || submitting.value) {
    return
  }
  submitting.value = true
  errorMessage.value = ''
  try {
    const response = await approveDesktopAuth({
      client: parsed.value.client,
      redirect_uri: parsed.value.redirectUri,
      state: parsed.value.state,
      code_challenge: parsed.value.codeChallenge,
      code_challenge_method: parsed.value.codeChallengeMethod,
    })
    if (!isSafeDesktopCallbackRedirect(response.redirect_url, parsed.value.redirectUri)) {
      errorMessage.value = '回调地址校验失败，已阻止跳转，请回到 BestCodex 重试。'
      return
    }
    approved.value = response
    navigateToDesktopCallback(response.redirect_url)
  } catch (error: unknown) {
    const err = error as { response?: { data?: { message?: string } }; message?: string }
    errorMessage.value =
      err.response?.data?.message || err.message || '授权失败，请刷新页面或重新发起登录。'
  } finally {
    submitting.value = false
  }
}

function handleDeny(): void {
  if (!parsed.value.valid || submitting.value) {
    return
  }
  denied.value = true
  const denyUrl = buildDesktopDenyRedirectUrl(parsed.value.redirectUri, parsed.value.state)
  if (denyUrl) {
    navigateToDesktopCallback(denyUrl)
  }
}

async function switchAccount(): Promise<void> {
  if (submitting.value) {
    return
  }
  await authStore.logout()
  await router.replace({
    path: '/login',
    query: { redirect: route.fullPath },
  })
}

async function copyCode(): Promise<void> {
  if (!approved.value?.code) {
    return
  }
  try {
    await navigator.clipboard.writeText(approved.value.code)
    copied.value = true
    appStore.showSuccess('授权码已复制')
    setTimeout(() => {
      copied.value = false
    }, 2000)
  } catch {
    appStore.showError('自动复制失败，请手动选中授权码复制')
  }
}
</script>
