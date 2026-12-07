// 验证码求解模型：共享的模型列表缓存 + 切换模型（设置页与侧栏切换器共用）
import { ref } from 'vue'
import { solverApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { SolverUpdatePayload } from '@/types/api'

const models = ref<string[]>([])
const loading = ref(false)
const error = ref('')
let loadedFor = ''

export function useSolverModels() {
  const { state } = useAppState()

  /** 拉取模型列表；不传 endpoint 时用已保存的配置，同一配置只拉一次（force 强制刷新） */
  async function loadModels(
    endpoint: Pick<SolverUpdatePayload, 'provider' | 'api_base' | 'api_key'> = {},
    force = false,
  ): Promise<string[]> {
    const key = JSON.stringify([endpoint.provider ?? state.solver?.provider, endpoint.api_base ?? state.solver?.api_base])
    if (!force && key === loadedFor && models.value.length) return models.value
    loading.value = true
    error.value = ''
    try {
      const res = await solverApi.models(endpoint)
      models.value = res.models
      loadedFor = key
    } catch (err) {
      error.value = err instanceof Error ? err.message : '获取模型列表失败'
      throw err
    } finally {
      loading.value = false
    }
    return models.value
  }

  async function saveSolver(payload: SolverUpdatePayload) {
    const res = await solverApi.update(payload)
    state.solver = res.solver
    return res.solver
  }

  return { models, loading, error, loadModels, saveSolver }
}
