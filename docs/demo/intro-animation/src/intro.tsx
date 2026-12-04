import React from 'react';
import {AbsoluteFill, Easing, Html5Audio, interpolate, spring, staticFile, useCurrentFrame} from 'remotion';
import timing from './timing.json';

const {scenes, beats, fps} = timing;
const orange = '#ffa018';
const ink = '#0c0b0a';

function move(frame: number, fromFrame: number, toFrame: number, from = 0, to = 1, easing = Easing.bezier(.22, .72, .22, 1)) {
  return interpolate(frame, [fromFrame, toFrame], [from, to], {
    easing,
    extrapolateLeft: 'clamp',
    extrapolateRight: 'clamp',
  });
}

function hit(frame: number, start: number) {
  return spring({frame: frame - start, fps, config: {damping: 14, stiffness: 166, mass: .73}});
}

function rise(frame: number, start: number, distance = 70) {
  const progress = move(frame, start, start + 19);
  return {opacity: progress, transform: `translateY(${distance * (1 - progress)}px)`};
}

function TerminalMark({size = 86}: {size?: number}) {
  return <svg viewBox="0 0 96 96" width={size} height={size} fill="none" aria-hidden>
    <path d="m22 24 24 24-24 24m35 0h20" stroke="currentColor" strokeWidth="9" strokeLinecap="round" strokeLinejoin="round"/>
  </svg>;
}

function Opening({frame}: {frame: number}) {
  const changing = move(frame, beats.promise - 2, beats.promise + 20);
  const firstHit = hit(frame, -2);
  const secondHit = hit(frame, beats.promise + 9);
  const ring = move(frame, 0, 49, .69, 1.12, Easing.out(Easing.cubic));
  return <>
    <svg className="opener-radar" viewBox="0 0 1920 1080" fill="none" aria-hidden>
      <g transform={`translate(960 540) scale(${ring})`}>
        {[330, 435, 534, 642].map((radius, index) =>
          <circle key={radius} r={radius} stroke={index % 2 ? '#941e08' : '#ff9f15'} strokeWidth={index === 1 ? 3 : 1.5}
            strokeDasharray={index === 1 ? '4 18' : undefined} opacity={.12 + .05 * index}/>)}
        <path d="M-650 0h1300M0-650v1300" stroke="#ff9f15" opacity=".16"/>
        <path d="M-387-201a437 437 0 0 1 409-235m356 666a437 437 0 0 1-405 207" stroke={orange} opacity=".58" strokeWidth="3"
          transform={`rotate(${frame * .81 - 16})`}/>
      </g>
    </svg>
    <div className="focus-brackets" aria-hidden style={{transform: `translate(-50%,-50%) scale(${move(frame, 0, 27, 1.22, 1)})`, opacity: .9 - changing * .8}}>
      <i/><i/><i/><i/>
    </div>
    <div className="question" style={{
      opacity: .6 + .4 * Math.min(1, firstHit),
      transform: `translate(-50%,-50%) translateY(${-297 * changing}px) scale(${(.91 + .09 * firstHit) * (1 - .66 * changing)})`,
    }}>电脑出问题<span>？</span></div>
    <div className="promise">
      <div className="promise-ai" style={rise(frame, beats.promise)}>让 <strong>AI</strong></div>
      <div className="promise-stamp" style={{
        opacity: move(frame, beats.promise + 7, beats.promise + 11),
        transform: `translateY(${126 * (1 - secondHit)}px) rotate(${-4.5 + 9 * (1 - secondHit)}deg) scale(${.83 + .17 * secondHit})`,
      }}>远程来查</div>
    </div>
  </>;
}

function Message({frame}: {frame: number}) {
  const entrance = hit(frame, 87);
  const leave = move(frame, beats.send, 164, 0, 1, Easing.in(Easing.cubic));
  const bend = move(frame, 91, 134);
  const signalX = move(frame, beats.send, 174, 960, 1460, Easing.inOut(Easing.cubic));
  return <>
    <svg className="flow-lines message-lines" viewBox="0 0 1920 1080" fill="none" aria-hidden>
      <path d="M-120 841C287 882 255 674 550 674h390c255 0 302-157 501-157h569" stroke="#593311" strokeWidth="4"/>
      <path d="M-120 841C287 882 255 674 550 674h390" stroke={orange} strokeWidth="4" opacity=".55" pathLength="1" strokeDasharray={bend + ' 1'}/>
      <path d="M1441 517h479" stroke={orange} opacity={.5 * leave} strokeWidth="4"/>
      <circle cx="125" cy="821" r="8" fill={orange} opacity=".7"/>
    </svg>
    <div className="message-wrap" style={{
      opacity: move(frame, 84, 94),
      transform: `translate(-50%,-50%) translate(${(signalX - 960) * leave}px,${95 * (1 - entrance)}px) rotate(${-3.4 + (1 - entrance) * 13 + leave * 8}deg) scale(${(.76 + .24 * entrance) * (1 - .94 * leave)})`,
    }}>
      <div className="message-label" style={rise(frame, 87, 24)}>告诉 AI 要查什么</div>
      <div className="speech">
        <div className="speech-first" style={rise(frame, 91, 50)}>帮我看看</div>
        <div style={rise(frame, 100, 56)}>软件为什么打不开<span>？</span></div>
        <div className="speech-arrow" aria-hidden>↗</div>
      </div>
    </div>
  </>;
}

function Signal({frame}: {frame: number}) {
  const start = beats.send;
  const end = 186;
  const amount = move(frame, start, end, 0, 1, Easing.linear);
  const x = interpolate(frame, [start, 158, 169, end], [1040, 1300, 1460, 960], {easing: Easing.inOut(Easing.sin)});
  const y = move(frame, start, 180, 565, 482);
  return <div className="signal" aria-hidden style={{left: x, top: y, opacity: Math.sin(amount * Math.PI), transform: `translate(-50%,-50%) rotate(${amount * 90}deg) scale(${.65 + Math.sin(amount * Math.PI) * 1.35})`}}/>;
}

function Lock({amount}: {amount: number}) {
  return <svg viewBox="0 0 150 150" width="155" height="155" fill="none" aria-hidden>
    <path d="M45 78V56a30 30 0 0 1 60 0v22" stroke={orange} strokeWidth="12" strokeLinecap="round" style={{transformOrigin: '45px 78px', transform: `translateY(${-13 * amount}px) rotate(${-27 * amount}deg)`, opacity: 1 - amount}}/>
    <rect x="30" y="70" width="90" height="63" rx="13" stroke={orange} strokeWidth="12" opacity={1 - amount}/>
    <path d="M75 96v10" stroke={orange} strokeWidth="10" strokeLinecap="round" opacity={1 - amount}/>
    <path d="m33 77 28 28 55-60" stroke={orange} strokeWidth="15" strokeLinecap="round" strokeLinejoin="round" pathLength="1" strokeDasharray={amount + ' 1'}/>
  </svg>;
}

function Permission({frame}: {frame: number}) {
  const arriving = move(frame, 156, 178);
  const unlocked = move(frame, beats.accept, 221);
  const zoom = move(frame, 227, 253, 0, 1, Easing.in(Easing.cubic));
  const radius = move(frame, beats.accept, 232, 115, 355);
  const ripple = move(frame, beats.accept, 232, .86, 0);
  const labelOut = 1 - move(frame, 229, 247);
  return <>
    <svg className="flow-lines" viewBox="0 0 1920 1080" fill="none" aria-hidden>
      <path d="M-50 763h303c124 0 127-246 280-246h912c140 0 126 208 272 208h250" stroke="#54320c" strokeWidth="4"/>
      <path d="M-50 763h303c124 0 127-246 280-246h912c140 0 126 208 272 208h250" stroke={orange} strokeWidth="4" pathLength="1"
        strokeDasharray={move(frame, 161, 220, .16, 1, Easing.inOut(Easing.cubic)) + ' 1'}/>
      <circle cx="960" cy="517" r={radius} opacity={ripple * Number(frame >= beats.accept)} stroke={orange} strokeWidth="3"/>
      <circle cx="96" cy="763" r="7" fill={orange}/><circle cx="1813" cy="725" r="7" fill={orange}/>
    </svg>
    <div className="machine" style={{
      opacity: arriving * (1 - move(frame, 249, 255)),
      transform: `translate(-50%,-50%) translate(${(1 - arriving) * 340}px,${zoom * 35}px) rotate(${(1 - arriving) * 11}deg) scale(${.72 + .28 * arriving + zoom * 5.5})`,
    }}>
      <div className="machine-screen"><span style={{opacity: 1 - move(frame, 232, 245)}}><Lock amount={unlocked}/></span></div>
      <div className="machine-stand"/>
    </div>
    <div className="permission-copy" style={{opacity: move(frame, 161, 176) * labelOut, transform: `translateY(${(1 - arriving) * 42}px)`}}>
      <div className="permission-lead">对方确认授权</div>
      <div className="permission-sub">{frame < beats.connected ? '在需要帮忙的电脑上确认' : '已连接，可随时断开'}</div>
    </div>
  </>;
}

const signalWave = 'M-15 580h228l48-48 64 88 67-116 61 65 43 11h82l55-80 70 161 84-284 83 326 68-126 37-7h101l47 51 62-92 66 35 41 6h165l67-44 53 64 55-20h283';
const logBars = [110, 201, 142, 237, 190, 121, 280, 170, 258, 132, 207, 121, 179, 256, 159];

function Diagnosis({frame}: {frame: number}) {
  const scanning = move(frame, 246, 289, 0, 1, Easing.inOut(Easing.cubic));
  const resolve = hit(frame, beats.result);
  const hideTrace = move(frame, beats.result, 310, 1, .27);
  const light = move(frame, 331, 343, 0, 1, Easing.inOut(Easing.cubic));
  return <>
    <svg className="flow-lines trace" viewBox="0 0 1920 1080" fill="none" aria-hidden style={{opacity: hideTrace}}>
      <g transform={`translate(0 ${move(frame, 251, 289, 72, 0)} )`}>
        {logBars.map((length, i) => <path key={i} d={`M${160 + i * 117} 580v${i % 2 ? -length : length}`}
          stroke="#be6f20" strokeWidth="3" opacity={move(frame, 249 + i, 264 + i, .08, .36)}/>)}
        <path d={signalWave} stroke="#6d3d14" strokeWidth="5" strokeLinejoin="round"/>
        <path d={signalWave} stroke={orange} strokeWidth="7" strokeLinejoin="round" pathLength="1" strokeDasharray={scanning + ' 1'}/>
      </g>
      <path d={`M${scanning * 1930} 200v680`} stroke={orange} strokeWidth="3" opacity={.55 * (1 - scanning)}/>
    </svg>
    <div className="scanning-copy" style={{opacity: move(frame, 247, 257) * (1 - move(frame, 280, 292)), transform: `translateY(${move(frame, 249, 278, 24, 0)}px)`}}>AI 正在查启动日志</div>
    <div className="result" style={{
      opacity: move(frame, beats.result - 1, beats.result + 4),
      transform: `translate(-50%,-50%) scale(${.72 + .28 * resolve})`,
    }}>
      <span>找到原因</span>
      <strong>磁盘空间不足</strong>
      <i style={{transform: `scaleX(${move(frame, 289, 313)})`}}/>
    </div>
    <div className="result-sweep" style={{height: 9 + 1300 * light, width: 1050 + 1900 * light, opacity: move(frame, 329, 336)}}/>
  </>;
}

function Closing({frame}: {frame: number}) {
  const slide = move(frame, 341, 367, 0, 1, Easing.inOut(Easing.cubic));
  const settle = hit(frame, 350);
  const word = move(frame, 352, 374);
  const fold = move(frame, 350, 372, 0, 1, Easing.out(Easing.cubic));
  return <>
    <div className="end-trail" aria-hidden style={{transform: `translate(-50%,-50%) skewX(-22deg) scaleX(${1 - slide * .92})`, opacity: 1 - slide}}/>
    <div className="end-orbit" aria-hidden style={{opacity: .6 * move(frame, 361, 401), transform: `translate(-50%,-50%) scale(${move(frame, 350, 450, .91, 1.11)})`}}/>
    <div className="closing">
      <div className="lockup">
        <div className="brand-mark" style={{
          opacity: move(frame, 347, 354),
          transform: `translateX(${253 * (1 - fold)}px) rotate(${-22 * (1 - settle)}deg) scale(${1 + .22 * (1 - settle)})`,
        }}><TerminalMark size={100}/></div>
        <div className="wordmark" style={{clipPath: `inset(0 ${100 * (1 - word)}% 0 0)`, transform: `translateX(${-55 * (1 - word)}px)`}}>Agenterm<span>.</span></div>
      </div>
      <div className="tagline" style={rise(frame, 365, 34)}>让你的 AI 远程帮忙</div>
      <div className="domain" style={rise(frame, 375, 26)}>agenterm.net <span>↗</span></div>
    </div>
  </>;
}

export function Intro() {
  const frame = useCurrentFrame();
  const sweep = move(frame, 66, 102, -1920, 1390, Easing.inOut(Easing.cubic));
  const backgroundGlow = frame >= scenes[1] && frame < scenes[2] ? '#241405' : '#191006';
  return <AbsoluteFill className="intro" style={{background: ink, '--glow': backgroundGlow} as React.CSSProperties}>
    <div className="stage-grain"/>
    {frame < scenes[1] && <Opening frame={frame}/>}
    {frame >= scenes[1] && frame < scenes[2] + 9 && <Message frame={frame}/>}
    {frame >= scenes[2] && frame < scenes[3] + 9 && <Permission frame={frame}/>}
    {frame >= scenes[3] && frame < scenes[4] + 6 && <Diagnosis frame={frame}/>}
    {frame >= scenes[4] && <Closing frame={frame}/>}
    {frame >= 66 && frame <= 102 && <div className="orange-sweep" style={{transform: `translateX(${sweep}px) skewX(-19deg)`}}/>}
    {frame >= beats.send && frame <= 186 && <Signal frame={frame}/>}
    <Html5Audio src={staticFile('soundtrack.wav')}/>
  </AbsoluteFill>;
}
