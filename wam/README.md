# wam: telemetria do WhatsApp Web (w:stats)

Todo cliente WhatsApp Web envia ao servidor buffers de eventos de uso no formato WAM, num IQ
`<iq xmlns="w:stats" type="set" to="s.whatsapp.net"><add t="<unix>">…bytes…</add></iq>`. Este pacote reproduz
esse envio. **Vem desligado**: nada acontece até o aplicativo chamar `Client.EnableWAM`.

```go
cli.EnableWAM(whatsmeow.WAMOptions{Sequence: minhaSequenciaPersistente})
defer cli.DisableWAM(ctx) // descarrega o que estiver na memória
```

`Sequence` guarda o número de sequência do buffer (`uint16`, contador por aparelho no cliente web). Persistir entre
reinícios é o que o cliente faz; `wam.MemorySequence` serve só para teste.

## O que é igual ao cliente web (revisão 1059754376)

- Formato do buffer, byte a byte: `wam/testdata/golden.json` é gerado por `testdata/gen.cjs`, que roda os módulos
  reais `WABinary` e `WAWebWamLibProtocol` do bundle; `go test ./wam` compara. Para conferir numa revisão nova:
  `node wam/testdata/gen.cjs <dir dos módulos> <rev> > wam/testdata/golden.json` e `go test ./wam`.
- Cadência (`WAWebWam`, `WAWebWamConstants`): eventos esperam até 5 s na memória; o primeiro buffer sai logo;
  depois rotaciona a cada 120 s se houver evento; teto de 50 000 bytes por buffer e 64 000 para enviar.
- Amostragem por peso: um evento de peso `w` entra com probabilidade `1/w` e é gravado com o valor `-w`.
- Globais em ordem crescente de id, só o que mudou desde o último evento (o tempo, id 47, vai em todo evento).
- Envio: erro 5xx repete com espera de 1 s a 120 s (duas tentativas, depois guarda para a próxima rodada); outro erro
  descarta o buffer.
- Portão (revisão 1059754376): o `MetaConfig` 371 vem `0` = `FALCO_MODE_WAM_ONLY`, ou seja, o cliente web manda WAM.
  Se um dia vier `4` (`FALCO_ONLY`), o cliente web para de mandar `w:stats` e este pacote deve ser desligado.

## Eventos

Só os dois que nascem de atividade real de mensagens (`WAWebPostE2eMessageSendMetric` e `…RecvMetric`):

| Evento | Id | Quando | Peso |
|---|---|---|---|
| `E2eMessageSend` | 476 | um ciphertext montado para um aparelho de destino | 20 (falha: 1) |
| `E2eMessageRecv` | 478 | um ciphertext recebido, decifrado ou não | 1000 (falha: 1) |

Os campos seguem a ordem em que o cliente web os preenche. Tipo de mídia ou de ciphertext que não esteja mapeado
**não gera evento** (melhor que relatar tipo errado).

## O que não tem

- Canal `private` (precisa de token ACS) e Falco.
- Beaconing (`seq` do id 3433, amostra de 1% das sessões do cliente web).
- Persistência de buffers não enviados entre reinícios (ficam só na memória).
- Falha de envio (`E2eMessageSend` com `e2eSuccessful=false`): o ponto de envio só reporta sucesso.
- Eventos de tela e de grupos (`typeOfGroup`, `localAddressingMode`), `e2eSenderType` de bots e coex.
- Globais de ambiente (`browser`, `deviceName`, `osVersion`, `numCpu`, `memClass`): só entram se o aplicativo os
  passar em `WAMOptions.Globals`. Os padrões saem de `store.GetWAVersion()` (`appVersion`, `webcRevision`) e valores
  fixos do cliente web (`platform`, `appBuild`, `webcEnv`, `webcWebPlatform`, `deviceClassification`). Um global que
  contradiga o payload de login é pior que não mandar: confira antes de ligar.
