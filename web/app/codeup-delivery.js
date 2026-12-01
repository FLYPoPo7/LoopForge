// Codeup-specific delivery card metadata. MR links are the API-returned links;
// source branches stay plain text until a branch route is explicitly supported.
(function () {
  function repository(mr) {
    const project=String(mr?.project||'');
    if(!project.startsWith('codeup:'))return null;
    try {
      const repo=new URL('https://'+project.slice(7)),link=new URL(String(mr.url||''));
      const route=link.pathname.match(/^(.*)\/(?:change|merge_request)\/([1-9]\d*)$/);
      if(repo.username||repo.password||repo.search||repo.hash||link.protocol!=='https:'||link.username||link.password||link.search||link.hash||!route||link.host!==repo.host||route[1]!==repo.pathname.replace(/\/$/,'')||(mr.iid&&Number(mr.iid)!==Number(route[2])))return null;
      const path=repo.pathname.replace(/^\/+|\/+$/g,'');
      if(!path)return null;
      let name=String(mr.repository||'').trim();
      if(!name||name===project||name===project.slice(7))name=path.split('/').pop();
      return {path,name,webUrl:repo.origin+'/'+path,sourceBranch:String(mr.sourceBranch||'').trim()};
    }catch{return null}
  }
  function matchesRepository(card,repo) {
    if(card.webUrl){
      try{
        const root=new URL(String(card.webUrl).replace(/\.git$/,'').replace(/\/+$/,'')),expected=new URL(repo.webUrl);
        return root.origin===expected.origin&&root.pathname===expected.pathname;
      }catch{return false}
    }
    return !card.path&&String(card.name||'').toLowerCase()===repo.name.toLowerCase();
  }
  window.LoopForgeCodeupDelivery={repository,matchesRepository};
})();
